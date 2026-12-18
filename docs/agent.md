# Mailbox-Labeler — Agent Operating Guide

> **Audience:** AI Agents, coding assistants, and MCP hosts operating Mailbox-Labeler on a user's behalf.
> For human-facing overview, see [README.md](../README.md) ([简体中文](../README.zh-CN.md)).
> For the installable Skill manifest, see [skills/mailbox-labeler/SKILL.md](../skills/mailbox-labeler/SKILL.md).

Mailbox-Labeler is designed to be operated by AI agents via its **built-in MCP stdio server (`mailbox-labeler mcp`)** or **structured CLI (`--json`)**. Humans should rarely need to touch YAML files, IMAP flags, or OAuth flows manually—the agent handles setup, dry-run validation, taxonomy tuning, and review-queue triage under strict safety invariants.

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
Decision / System One API  (POST /v1/systemone or /v1/decisions)
   │  returns calibrated probabilities (noul / choice / score)
   ▼
policy.Decide (deterministic Go gate: safety first → owner veto → life labels → review fallback)
   │
   ├──► SQLite mailbox.db (idempotent cache keyed by pack_version + per-backend sync cursor)
   └──► Remote label/folder write (ONLY when --apply / apply=true; grouped UID COPY on Gmail IMAP)
```

### Hard Invariants You Can Rely On (and Must Enforce)
1. **No Send / No Delete:** Mailbox-Labeler never sends email and never permanently deletes messages.
2. **Unread Preservation:** IMAP fetches always use `BODY.PEEK[]` (`\Seen` is never modified).
3. **Deterministic Policy Ownership:** The decision model never receives raw mailbox write instructions. Go code evaluates thresholds, owner vetoes (`known_senders`, `campus_domains`), and review routing.
4. **Resumable & Idempotent:** Every classified message is cached in SQLite under `effective_pack_version` (`<sha256[:16]>` or `<sha256[:16]>:compact`). Re-running `sync` skips already-classified messages automatically; editing `taxonomy.yaml` changes `pack_version` and selectively reclassifies on next sync.
5. **Secret Hygiene:** Never print, copy into git, or echo `.env`, `IMAP_PASS`, `DECISION_API_KEY`, `STARTLUX_API_KEY`, `TYPESAFE_API_KEY`, `credentials.json`, or `token.json`. `mailbox_status` / `status --json` intentionally redact secrets and only report booleans like `decision_api_key_set`.

---

## 2. Preflight & Setup Protocol (Step-by-Step)

When asked to set up or run Mailbox-Labeler from scratch, execute these steps in order:

### Step 1: Build Binary
```bash
go build -o ./bin/mailbox-labeler ./cmd/mailbox-labeler
```
(Or `make build`.) Confirm Go tests pass if modifying code: `make test`.

### Step 2: Configure Decision / System One Endpoint
Default endpoint if omitted: `http://127.0.0.1:8000/v1/systemone`. Both `/v1/systemone` and `/v1/decisions` paths are supported (bare base URLs automatically append `/v1/systemone`; explicit paths are preserved as-is).
- Ask the user for their `DECISION_ENDPOINT`, `DECISION_MODEL`, and whether Bearer auth (`DECISION_API_KEY`) is required.
- Multi-model endpoints require an exact `DECISION_MODEL` ID; single-model endpoints can work with `DECISION_ENDPOINT` alone (legacy `STARTLUX_*` / `TYPESAFE_*` env aliases remain supported).

### Step 3: Select Backend Mode & Credentials

| Criterion | `imap` (Recommended) | `standalone` (Gmail API) |
| --- | --- | --- |
| Setup friction | Low — App Password / 授权码 only | High — GCP project + Desktop OAuth JSON |
| Supported providers | Gmail, QQ, 163/126, iCloud, Fastmail, Proton Bridge, self-hosted | Gmail only |
| Real-time push | RFC 2177 `IDLE` (no public webhook needed) | Cloud Pub/Sub (`users.watch`) |
| Multi-label support | Native on Gmail (`X-GM-EXT-1`), `copy`/`move` elsewhere | Native Gmail labels |
| Sync cursor | Isolated `imap_cursor:<host>:<user>:<inbox>` (`UIDVALIDITY:UID`) | `history_id` |

Have the user place credentials in `.env` (in the repo working dir or `~/.config/mailbox-labeler/.env`):
```dotenv
MAILBOX_LABELER_MODE=imap
IMAP_HOST=imap.gmail.com:993
IMAP_USER=you@example.com
IMAP_PASS=xxxx-xxxx-xxxx-xxxx

DECISION_ENDPOINT=http://127.0.0.1:8000/v1/systemone
DECISION_MODEL=<your-decision-model-id>
# DECISION_API_KEY=<optional-bearer-token>
```

### Step 4: Configure Categories (Optional Starter Set) & Safe Tag-Only Mode
The default `taxonomy.yaml` provides an **optional starter set** of categories — always walk the user through customizing them before running `labels ensure` or `--apply`:
```bash
./bin/mailbox-labeler labels init            # optional starter categories
# Or start from a blank slate with zero preset categories:
# ./bin/mailbox-labeler labels init --empty
./bin/mailbox-labeler labels list --json
```
Ask the user which categories they want to keep, rename (English/Chinese/etc.), edit, disable/remove, or add (plus optional `owner` hints like `known_senders` / `campus_domains`):
- Via **MCP**: use `mailbox_labels_manage` (`add`, `set`, `enable`, `disable`, `remove`, `replace`, `owner`).
- Via **CLI**: use `labels add`, `labels set`, `labels enable`, `labels disable`, and `labels remove`.

Then ensure safe tag-only mode and check preflight status:
```bash
./bin/mailbox-labeler safety spam dump off
./bin/mailbox-labeler safety fraud dump off
./bin/mailbox-labeler status --json
```
Verify from JSON output:
- `backend_connected == true`
- `taxonomy.spam_dump_to_spam == false` and `taxonomy.fraud_dump_to_spam == false`
- `decision_endpoint` and `decision_model` match the configured Decision / System One endpoint
- `taxonomy.enabled_labels` matches the user's chosen categories

### Step 5: Dry-Run First & Inspect Quality
```bash
./bin/mailbox-labeler sync --max 20 --json
```
Inspect `items` and `label_counts`:
- Check whether any legitimate bank/campus/forwarded emails received high `fraud` scores (verify `include_auth: true` and `body_mode: "rendered"`).
- Check whether recurring senders belong in `owner.known_senders` or `owner.campus_domains` in `taxonomy.yaml`.
- Present a concise summary table to the user and ask for confirmation before running `--apply`.

### Step 6: Apply Labels & Optional Backfill / Daemon
```bash
./bin/mailbox-labeler labels ensure
./bin/mailbox-labeler sync --max 20 --apply --json
# Backfill recent history safely (resumable if interrupted):
./bin/mailbox-labeler sync --since 7d --apply --json
```
Only enable `safety spam dump on` / `safety fraud dump on` after the user explicitly confirms review precision.

---

## 3. MCP Integration (`mailbox-labeler mcp`)

Mailbox-Labeler ships a zero-dependency stdio JSON-RPC 2.0 MCP server.

### Registration Snippet
```json
{
  "mcpServers": {
    "mailbox-labeler": {
      "command": "/path/to/mailbox-labeler",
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
| `mailbox_labels_manage` | Mutating | `init` (`empty`), `ensure`, `add`/`set`/`enable`/`disable`/`remove`/`replace` categories, `owner` hints, or toggle `safety` (`enabled` / `dump_to_gmail_spam`) |
| `mailbox_sync` | Dry-run default (`apply=false`) | Run incremental / `--since` / `--full` classification and return structured summary |
| `mailbox_classify` | Dry-run default (`apply=false`) | Inspect one email (`id` or `eml_path`) with full `auth`, `answers`, and `decision` |
| `mailbox_review_list` | Read-only | Fetch `待复核` items with spam/fraud scores and policy notes |
| `mailbox_review_resolve` | Mutating (`apply=false` default) | Resolve review items as `accept` or `spam` |

Full JSON input schemas live in [skills/mailbox-labeler/references/mcp-tools.md](../skills/mailbox-labeler/references/mcp-tools.md).

---

## 4. Structured CLI Reference (`--json`)

When operating via shell instead of MCP, always prefer `--json` for deterministic parsing:

| Command | Output |
| --- | --- |
| `mailbox-labeler status [--offline] --json` | `StatusReport` JSON (never prints secrets) |
| `mailbox-labeler labels list --json` | `{ pack_version, effective_pack_version, safety, owner, labels }` |
| `mailbox-labeler sync [--max N] [--since 7d] [--full] [--apply] --json` | `SyncSummary` JSON with counts, `label_counts`, and sample `items` |
| `mailbox-labeler classify --id ID [--apply] --json` | Full email metadata, `auth`, `usage`, `answers`, and `decision` |
| `mailbox-labeler review [--limit N] --json` | Array of `ReviewItem` with `spam_score`, `fraud_score`, `labels`, `notes` |
| `mailbox-labeler review --id ID --accept\|--spam [--apply] --json` | Resolution receipt |

Diagnostic logs always write to `stderr`; structured JSON writes cleanly to `stdout`.

---

## 5. Performance & Throughput Engineering Notes

- **3-Stage IMAP Batch Pipeline:** When syncing >1 message over IMAP, Mailbox-Labeler automatically pipelines `FetchBatch(16)` (`UID FETCH BODY.PEEK[]`) → `N` parallel classifier workers → grouped `ApplyBatch(8)` (one `UID COPY` per label on Gmail). This eliminates WAN IMAP round-trip stalls and keeps your decision backend saturated.
- **Compact Pack vs Packing Multiple Emails:** **Compact mode (`MAILBOX_LABELER_PACK_MODE=compact`, default)** collapses mutually exclusive life categories into a single `choice.category` pass (5 questions instead of 13, ~4× faster) and drops redundant `snippet` when `body_text` is present. Do not concatenate multiple unrelated emails into one `state`.
- **Large Historical Backfills (e.g. 60+ days):**
  - Classification latency scales roughly linearly with input token count.
  - To speed up multi-thousand-message backfills: lower `MAILBOX_LABELER_BODY_MAX_CHARS=1500` (~1.6× faster with minimal accuracy impact) or temporarily point `DECISION_MODEL` to a smaller/faster model, then switch back for steady-state `serve`.

---

## 6. Troubleshooting Cheatsheet

| Symptom | Cause & Fix |
| --- | --- |
| `401 Unauthorized` from decision endpoint | Set `DECISION_API_KEY` in `.env` (required when your endpoint enforces Bearer auth). |
| `model not found` from decision endpoint | Verify available model IDs on your endpoint (e.g. `GET <base>/v1/models`) and set exact `DECISION_MODEL` in `.env`. |
| Gmail IMAP login fails | Enable 2FA on the Google account and generate a 16-character **App Password** for `IMAP_PASS`. |
| NetEase 163 / 126 `Unsafe Login` | Use the provider's IMAP 授权码; Mailbox-Labeler automatically sends RFC 2971 `ID` after login. |
| High fraud false positives on banks/forwarding | Ensure `MAILBOX_LABELER_INCLUDE_AUTH=true` and `MAILBOX_LABELER_BODY_MODE=rendered` (both default). Add trusted institutional domains to `owner.campus_domains` or `owner.known_senders`. |
| `ErrCursorExpired` | IMAP `UIDVALIDITY` changed or Gmail `history_id` aged out; Mailbox-Labeler automatically falls back to a recent scan. |
