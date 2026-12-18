# Design

Mailbox-Labeler is an **agent-first personal mail classifier** written in Go. Any **Decision / System One** (`/v1/decisions` or `/v1/systemone`) compatible endpoint evaluates calibrated safety and category probabilities from a schema-validated JSON state; deterministic Go policy owns thresholds, owner vetoes, review routing, and mailbox writes.

## Goals

- Classify mixed Chinese/English mail into **life categories**, not only spam
- Work with **any standard email provider** via zero-OAuth **IMAP** (Gmail, QQ, 163/126, iCloud, Fastmail, Proton Bridge, self-hosted) as well as **standalone Gmail API OAuth**
- Keep the taxonomy in YAML so humans or AI agents can tune labels without touching code
- Extract email authentication & delivery signals (`SPF`/`DKIM`/`DMARC`, alignment, ESP, forwarding, link domains) and clean HTML DOM text to eliminate phishing false positives
- Work with **any Decision / System One API** (`/v1/decisions` or `/v1/systemone`), whether self-hosted locally (so mail never leaves your machine) or hosted remotely
- Expose both a **built-in MCP stdio server (`mailbox-labeler mcp`)** and **`--json` CLI** for seamless AI agent operation
- Never commit credentials, tokens, or personal mailbox data

## Non-Goals

- Sending or deleting mail
- A hosted multi-user SaaS product
- Direct Gmail webhooks without Cloud Pub/Sub (use IMAP `IDLE` for zero-infrastructure real-time push)

## Architecture

```mermaid
flowchart TD
  agent["AI Agent / MCP Client / Skill"] -->|stdio JSON-RPC or --json CLI| cli["cmd/mailbox-labeler (CLI + MCP + serve)"]
  inbox["Mailbox (IMAP or Gmail API)"] -->|BODY.PEEK / FetchBatch| parse["mail.ParseEML (charset + HTML DOM + email.auth)"]
  parse --> build["classify.BuildRequest (compact 5Q choice / full 13Q noul)"]
  yaml["taxonomy.yaml"] --> pack["Pack version hash"]
  pack --> build
  build --> schema["JSON Schema validate"]
  schema --> dec["Decision / System One API (/v1/decisions or /v1/systemone)"]
  dec --> pol["policy.Decide (safety gate + veto + labels + review)"]
  pol --> db[("SQLite mailbox.db")]
  pol -->|ApplyBatch / UID COPY| inbox
```

### Packages

| Package | Role |
| --- | --- |
| `cmd/mailbox-labeler` | CLI (`auth`, `status`, `labels`, `safety`, `classify`, `sync`, `review`, `eval`, `serve`, `mcp`) |
| `internal/mailbox` | Provider-agnostic `Client`, `BatchFetcher`, `BatchApplier`, `PushWatcher`, `IdleWatcher` interfaces |
| `internal/imapx` | IMAP backend: TLS/STARTTLS, RFC 2971 `ID`, `X-GM-EXT-1` multi-label, `UIDVALIDITY:UID` sync, `\Junk` auto-discovery, `FetchBatch`/`ApplyBatch`, `IDLE` |
| `internal/gmailx` | Standalone Gmail API backend: Desktop OAuth, `history.list`, labels, Pub/Sub push, `users.watch` |
| `internal/mail` | RFC822 MIME decoding (UTF-8, Windows-1252, GBK/GB18030, Big5), HTML DOM renderer, `email.auth` extraction |
| `internal/taxonomy` | YAML document, validation, SHA-256 pack version hash |
| `internal/classify` | Compact 5Q (`choice`) and full 13Q (`noul`/`score`) request builder & runner |
| `internal/policy` | Deterministic safety gate, owner veto, multi-label & score mapping, review fallback |
| `internal/typesafe` | Decision / System One (`/v1/decisions`, `/v1/systemone`) HTTP client, retries, JSON Schema validation |
| `internal/store` | SQLite classification cache + per-backend sync cursors (`history_id`, `imap_cursor:...`) |
| `internal/config` | XDG paths, mode resolution, IMAP config, tuning env vars, dotenv |

## Classification Pipeline

1. **Ingest** — Fetch raw RFC822 via `BODY.PEEK[]` (IMAP, unread preserved) or `messages.get format=raw` (Gmail API); skip messages already in Spam.
2. **Parse & Feature Extraction** — Decode MIME charsets (`Windows-1252`, `GB2312/GBK/GB18030`, `Big5`), render HTML DOM to clean readable text (default `rendered`, configurable to `text` or `raw_html`), and extract structured `email.auth` signals (`spf`, `dkim`, `dmarc`, `dkim_pass_domains`, `dkim_from_aligned`, `return_path_domain`, `reply_to_mismatch`, `sending_service`, `forwarded_via`, `link_domains`, `has_aligned_link`).
3. **Question Pack** —
   - **`compact` (default, ~4× faster):** 5 questions (`safety.spam`, `safety.fraud`, `choice.category`, `label.needs_reply`, `scale.notice_level`), omitting redundant `state.taxonomy` and duplicate `snippet`.
   - **`full`:** 13 independent `noul`/`score` questions referencing `state.taxonomy`.
4. **Validate** — Every outgoing request is validated against `schemas/systemone-request.v1.json`.
5. **Policy Gate** — Deterministic Go rules decide final labels, spam routing, and review flags.

## Safety Gate

Evaluated **before** life categories:

1. High-confidence spam or fraud (`noul ≥ threshold`):
   - If `dump_to_gmail_spam: true` (and not vetoed by `known_senders`/`campus_domains`), move to Spam (`\Junk`), remove `INBOX`, and tag `安全` for fraud.
   - If `dump_to_gmail_spam: false`, keep in `INBOX`, tag `待复核` (plus `安全` for fraud), and still allow life labels so nothing is lost.
2. Known sender or campus domain **vetoes** auto-spam → `待复核`.
3. Gray zone (`gray_min ≤ noul < threshold`) → `待复核`, then continue evaluating life labels.
4. No life label fired (and `choice.category` did not confidently select `other`) → `待复核`.

Safety rules and spam-dump flags can be toggled via CLI (`mailbox-labeler safety spam|fraud [dump] on|off`) or MCP (`mailbox_labels_manage`).

## 3-Stage IMAP Batch Pipeline

When syncing multiple messages in IMAP mode, `sync` runs a 3-stage streaming pipeline:

1. **Batch Fetcher** — Prefetches 16 messages per `UID FETCH <set> BODY.PEEK[]` round-trip (reusing selected mailbox state).
2. **Parallel Classifiers** — `MAILBOX_LABELER_CONCURRENCY` (default `8`) workers stream requests continuously to the decision endpoint with zero chunk-barrier stalls.
3. **Batch Applier & Persister** — Groups label writes into one `UID COPY <uidSet> <label>` per label on Gmail IMAP and checkpoints immediately to SQLite for clean resumability.

## Pack Version & Resumability

`Document.PackVersion()` hashes `safety + labels + owner` (first 8 bytes of SHA-256 hex). `EffectivePackVersion()` appends `:compact` in compact mode. SQLite skips any message already stored under the same effective pack version, so large backfills (`--since 60d`) resume instantly after interruption and taxonomy edits cleanly reclassify affected mail.

## MCP Server (`mailbox-labeler mcp`)

Mailbox-Labeler embeds a zero-dependency JSON-RPC 2.0 MCP server over stdio (`stdin`/`stdout`, logs on `stderr`) exposing 7 tools (`mailbox_status`, `mailbox_labels_list`, `mailbox_labels_manage`, `mailbox_sync`, `mailbox_classify`, `mailbox_review_list`, `mailbox_review_resolve`). See [docs/agent.md](agent.md) and [skills/mailbox-labeler/references/mcp-tools.md](../skills/mailbox-labeler/references/mcp-tools.md).

## Privacy & Secret Hygiene

- Pointing `DECISION_ENDPOINT` at a self-hosted local Decision / System One endpoint keeps email contents completely on your host.
- Secrets (`.env`, `credentials.json`, `token.json`) and local state (`mailbox.db`) are gitignored and excluded from Docker images.
- `status --json` and `mailbox_status` never emit passwords or API keys.
