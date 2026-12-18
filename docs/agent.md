# MailboxBoy — Agent Operating Guide

> **Audience:** AI Agents, coding assistants, and MCP hosts operating MailboxBoy on a user's behalf.
> For human-facing overview, see [README.md](../README.md) ([简体中文](../README.zh-CN.md)).
> For the installable Skill manifest, see [skills/mailboxboy/SKILL.md](../skills/mailboxboy/SKILL.md).

MailboxBoy is designed to be operated by AI agents via its **built-in MCP stdio server (`mailboxboy mcp`)** or **structured CLI (`--json`)**. Humans should rarely need to touch YAML files, IMAP flags, or OAuth flows manually—the agent handles setup, dry-run validation, taxonomy tuning, and review-queue triage under strict safety invariants.

---

## 1. Core Architecture & Invariants

```text
Mailbox (IMAP or Gmail API)
   │  BODY.PEEK[] (never marks unread mail as read)
   ▼
mail.ParseEML (charset decode + HTML DOM renderer + SPF/DKIM/DMARC/ESP/link auth extraction)
   │
   ▼
classify.BuildRequest (compact 5Q choice pack or full 13Q noul pack, schema-validated)
   │
   ▼
Local StartLux-Decision / oMLX  (POST /v1/systemone)
   │  returns calibrated probabilities (noul / choice / score)
   ▼
policy.Decide (deterministic Go gate: safety first → owner veto → life labels → review fallback)
   │
   ├──► SQLite mailbox.db (idempotent cache keyed by pack_version + per-backend sync cursor)
   └──► Remote label/folder write (ONLY when --apply / apply=true; grouped UID COPY on Gmail IMAP)
```

### Hard Invariants You Can Rely On (and Must Enforce)
1. **No Send / No Delete:** MailboxBoy never sends email and never permanently deletes messages.
2. **Unread Preservation:** IMAP fetches always use `BODY.PEEK[]` (`\Seen` is never modified).
3. **Deterministic Policy Ownership:** The local model never receives raw mailbox write instructions. Go code evaluates thresholds, owner vetoes (`known_senders`, `campus_domains`), and review routing.
4. **Resumable & Idempotent:** Every classified message is cached in SQLite under `effective_pack_version` (`<sha256[:16]>` or `<sha256[:16]>:compact`). Re-running `sync` skips already-classified messages automatically; editing `taxonomy.yaml` changes `pack_version` and selectively reclassifies on next sync.
5. **Secret Hygiene:** Never print, copy into git, or echo `.env`, `IMAP_PASS`, `STARTLUX_API_KEY`, `TYPESAFE_API_KEY`, `credentials.json`, or `token.json`. `mailbox_status` / `status --json` intentionally redact secrets and only report booleans like `decision_api_key_set`.

---

## 2. Preflight & Setup Protocol (Step-by-Step)

When asked to set up or run MailboxBoy from scratch, execute these steps in order:

### Step 1: Build Binary
```bash
go build -o ./bin/mailboxboy ./cmd/mailboxboy
```
(Or `make build`.) Confirm Go tests pass if modifying code: `make test`.

### Step 2: Verify Local StartLux-Decision Server
Default endpoint: `http://127.0.0.1:8000/v1/systemone`.
- Check reachability (e.g. `GET http://127.0.0.1:8000/v1/models` or ask the user for their port/model).
- Multi-model servers such as **oMLX** require `STARTLUX_MODEL` (exact model ID) and usually `STARTLUX_API_KEY` (Bearer token) in `.env`.
- Single-model StartLux servers work with `STARTLUX_ENDPOINT` alone (no key required).

### Step 3: Select Backend Mode & Credentials

| Criterion | `imap` (Recommended) | `standalone` (Gmail API) |
| --- | --- | --- |
| Setup friction | Low — App Password / 授权码 only | High — GCP project + Desktop OAuth JSON |
| Supported providers | Gmail, QQ, 163/126, iCloud, Fastmail, Proton Bridge, self-hosted | Gmail only |
| Real-time push | RFC 2177 `IDLE` (no public webhook needed) | Cloud Pub/Sub (`users.watch`) |
| Multi-label support | Native on Gmail (`X-GM-EXT-1`), `copy`/`move` elsewhere | Native Gmail labels |
| Sync cursor | Isolated `imap_cursor:<host>:<user>:<inbox>` (`UIDVALIDITY:UID`) | `history_id` |

Have the user place credentials in `.env` (in the repo working dir or `~/.config/mailboxboy/.env`):
```dotenv
MAILBOXBOY_MODE=imap
IMAP_HOST=imap.gmail.com:993
IMAP_USER=you@example.com
IMAP_PASS=xxxx-xxxx-xxxx-xxxx

STARTLUX_ENDPOINT=http://127.0.0.1:8000/v1/systemone
STARTLUX_MODEL=<your-local-model-id>
# STARTLUX_API_KEY=<optional-bearer-token>
```

### Step 4: Initialize Taxonomy in Safe Tag-Only Mode
```bash
./bin/mailboxboy labels init
./bin/mailboxboy safety spam dump off
./bin/mailboxboy safety fraud dump off
./bin/mailboxboy status --json
```
Verify from JSON output:
- `backend_connected == true`
- `taxonomy.spam_dump_to_spam == false` and `taxonomy.fraud_dump_to_spam == false`
- `decision_endpoint` and `decision_model` match the running local server

### Step 5: Dry-Run First & Inspect Quality
```bash
./bin/mailboxboy sync --max 20 --json
```
Inspect `items` and `label_counts`:
- Check whether any legitimate bank/campus/forwarded emails received high `fraud` scores (verify `include_auth: true` and `body_mode: "rendered"`).
- Check whether recurring senders belong in `owner.known_senders` or `owner.campus_domains` in `taxonomy.yaml`.
- Present a concise summary table to the user and ask for confirmation before running `--apply`.

### Step 6: Apply Labels & Optional Backfill / Daemon
```bash
./bin/mailboxboy labels ensure
./bin/mailboxboy sync --max 20 --apply --json
# Backfill recent history safely (resumable if interrupted):
./bin/mailboxboy sync --since 7d --apply --json
```
Only enable `safety spam dump on` / `safety fraud dump on` after the user explicitly confirms review precision.

---

## 3. MCP Integration (`mailboxboy mcp`)

MailboxBoy ships a zero-dependency stdio JSON-RPC 2.0 MCP server.

### Registration Snippet
```json
{
  "mcpServers": {
    "mailboxboy": {
      "command": "/path/to/mailboxboy",
      "args": ["mcp"]
    }
  }
}
```

### Tool Summary

| Tool | Safety | Primary Use |
| --- | --- | --- |
| `mailbox_status` | Read-only | Preflight check of mode, backend, model, taxonomy, and DB stats |
| `mailbox_labels_list` | Read-only | Read current `taxonomy.yaml`, safety thresholds, and pack hash |
| `mailbox_labels_manage` | Mutating | `init`, `ensure`, `add`, `set`, `disable`, or toggle `safety` (`enabled` / `dump_to_gmail_spam`) |
| `mailbox_sync` | Dry-run default (`apply=false`) | Run incremental / `--since` / `--full` classification and return structured summary |
| `mailbox_classify` | Dry-run default (`apply=false`) | Inspect one email (`id` or `eml_path`) with full `auth`, `answers`, and `decision` |
| `mailbox_review_list` | Read-only | Fetch `待复核` items with spam/fraud scores and policy notes |
| `mailbox_review_resolve` | Mutating (`apply=false` default) | Resolve review items as `accept` or `spam` |

Full JSON input schemas live in [skills/mailboxboy/references/mcp-tools.md](../skills/mailboxboy/references/mcp-tools.md).

---

## 4. Structured CLI Reference (`--json`)

When operating via shell instead of MCP, always prefer `--json` for deterministic parsing:

| Command | Output |
| --- | --- |
| `mailboxboy status [--offline] --json` | `StatusReport` JSON (never prints secrets) |
| `mailboxboy labels list --json` | `{ pack_version, effective_pack_version, safety, owner, labels }` |
| `mailboxboy sync [--max N] [--since 7d] [--full] [--apply] --json` | `SyncSummary` JSON with counts, `label_counts`, and sample `items` |
| `mailboxboy classify --id ID [--apply] --json` | Full email metadata, `auth`, `usage`, `answers`, and `decision` |
| `mailboxboy review [--limit N] --json` | Array of `ReviewItem` with `spam_score`, `fraud_score`, `labels`, `notes` |
| `mailboxboy review --id ID --accept\|--spam [--apply] --json` | Resolution receipt |

Diagnostic logs always write to `stderr`; structured JSON writes cleanly to `stdout`.

---

## 5. Performance & Throughput Engineering Notes

- **3-Stage IMAP Batch Pipeline:** When syncing >1 message over IMAP, MailboxBoy automatically pipelines `FetchBatch(16)` (`UID FETCH BODY.PEEK[]`) → `N` parallel classifier workers → grouped `ApplyBatch(8)` (one `UID COPY` per label on Gmail). This eliminates WAN IMAP round-trip stalls and keeps the local GPU near 100% utilization.
- **Instant Models vs Packing Multiple Emails:** StartLux `Instant` models use bidirectional attention without cross-question KV sharing. **Compact mode (`MAILBOXBOY_PACK_MODE=compact`, default)** collapses mutually exclusive life categories into a single `choice.category` pass (5 questions instead of 13, ~4× faster) and drops redundant `snippet` when `body_text` is present. Do not concatenate multiple unrelated emails into one `state`.
- **Large Historical Backfills (e.g. 60+ days):**
  - Throughput on local MLX is roughly linear in total input tokens.
  - To speed up multi-thousand-message backfills: lower `MAILBOXBOY_BODY_MAX_CHARS=1500` (~1.6× faster with minimal accuracy impact) or temporarily point `STARTLUX_MODEL` to a smaller `0.8B-Instant` model (~3–4× faster), then switch back to `4B-Instant` for `serve`.

---

## 6. Troubleshooting Cheatsheet

| Symptom | Cause & Fix |
| --- | --- |
| `401 Unauthorized` from local `:8000` | Set `STARTLUX_API_KEY` in `.env` (required by oMLX when auth is enabled). |
| `model not found` from oMLX | Query `GET http://127.0.0.1:8000/v1/models` and set exact `STARTLUX_MODEL` in `.env`. |
| Gmail IMAP login fails | Enable 2FA on the Google account and generate a 16-character **App Password** for `IMAP_PASS`. |
| NetEase 163 / 126 `Unsafe Login` | Use the provider's IMAP 授权码; MailboxBoy automatically sends RFC 2971 `ID` after login. |
| High fraud false positives on banks/forwarding | Ensure `MAILBOXBOY_INCLUDE_AUTH=true` and `MAILBOXBOY_BODY_MODE=rendered` (both default). Add trusted institutional domains to `owner.campus_domains` or `owner.known_senders`. |
| `ErrCursorExpired` | IMAP `UIDVALIDITY` changed or Gmail `history_id` aged out; MailboxBoy automatically falls back to a recent scan. |
