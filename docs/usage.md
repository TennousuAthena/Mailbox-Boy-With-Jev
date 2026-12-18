# Usage

## Prerequisites

- Go 1.24+
- Any **Decision / System One** compatible server (`/v1/decisions` or `/v1/systemone`, local or remote)
- Choose a mailbox mode:
  - **IMAP mode (`--mode imap`)**: IMAP server + username + App Password / 授权码 (no Google Cloud project required)
  - **Standalone mode (`--mode standalone`)**: A Google Cloud project with **Gmail API** enabled and an OAuth **Desktop** client JSON (`installed`)

## One-time setup

```bash
cd Mailbox-Labeler
cp .env.example .env

go run ./cmd/mailbox-labeler labels init
```

This writes `~/.config/mailbox-labeler/taxonomy.yaml` from `configs/default-taxonomy.yaml`.

### IMAP mode setup

Add your IMAP credentials to `.env`:

```bash
MAILBOX_LABELER_MODE=imap
IMAP_HOST=imap.gmail.com:993   # or imap.qq.com:993, imap.163.com:993, imap.mail.me.com:993, imap.fastmail.com:993
IMAP_USER=you@example.com
IMAP_PASS=xxxx-xxxx-xxxx-xxxx  # Gmail App Password or provider 授权码
# IMAP_LABEL_MODE=auto         # auto (Gmail multi-label / copy) | copy | move
# IMAP_LABEL_PREFIX=           # optional folder prefix, e.g. Mailbox-Labeler/
```

Verify connectivity, capabilities, and detected spam folder:

```bash
go run ./cmd/mailbox-labeler auth
```

Create the taxonomy labels/folders:

```bash
go run ./cmd/mailbox-labeler labels ensure
```

### Standalone (Google OAuth) setup

Download a Desktop OAuth client JSON from Google Cloud Console (tip: [Personal Mode shortcut](https://console.cloud.google.com/auth/overview/personal?apis=ws&clientType=desktop) avoids the 7-day testing token expiry) and save it as:

```text
~/.config/mailbox-labeler/credentials.json
```

Authorize (browser opens; keep the CLI running until it prints `saved token`):

```bash
go run ./cmd/mailbox-labeler --mode standalone auth
```

Create the Gmail labels named in the taxonomy (`校园`, `金融`, `通知/重要`, …):

```bash
go run ./cmd/mailbox-labeler --mode standalone labels ensure
```

## First classification

Dry-run (decision endpoint is called; mailbox is **not** modified):

```bash
go run ./cmd/mailbox-labeler sync --max 20
```

Write labels:

```bash
go run ./cmd/mailbox-labeler sync --max 20 --apply
```

Re-scan the latest INBOX page (ignores the history cursor), or backfill a date range:

```bash
go run ./cmd/mailbox-labeler sync --max 100 --apply --full
go run ./cmd/mailbox-labeler sync --since 7d --apply
go run ./cmd/mailbox-labeler sync --since 2026-10-18 --concurrency 8 --apply
```

Daemon (poll + HTTP). Default **applies** labels:

```bash
go run ./cmd/mailbox-labeler serve
```

- Health: `curl http://127.0.0.1:8080/healthz`
- Status: `curl http://127.0.0.1:8080/status`
- Kick: `curl -X POST http://127.0.0.1:8080/hooks/sync`

## Taxonomy

Edit `~/.config/mailbox-labeler/taxonomy.yaml` (or `./config/taxonomy.yaml` in Docker).

### Noul label

```yaml
- id: pets
  enabled: true
  type: noul
  name: 宠物
  gmail: 宠物
  threshold: 0.65
  description: >
    Mail about the owner's animals.
```

CLI equivalent:

```bash
go run ./cmd/mailbox-labeler labels add --id pets --name 宠物 --desc "Mail about the owner's animals." --gmail 宠物
go run ./cmd/mailbox-labeler labels ensure
```

`id` must match `^[a-z][a-z0-9_]*$`. At most 40 enabled user labels.

### Score label

Levels are ordered. Only the **selected** level’s `gmail` is written. Omit `gmail` for a rung that should not appear in Gmail (例行通知).

### Safety switches

```bash
go run ./cmd/mailbox-labeler safety spam off
go run ./cmd/mailbox-labeler safety fraud on
go run ./cmd/mailbox-labeler labels list
```

### Owner hints

In YAML `owner:`:

- `note` — always sent (language, how to read the mailbox)
- `known_senders` — full From addresses that veto auto-spam
- `campus_domains` — domains that veto auto-spam

Changing descriptions changes the **pack version**; already-classified messages are classified again on the next sync.

## CLI reference

| Command | Purpose |
| --- | --- |
| `auth` | Desktop OAuth; writes `token.json` |
| `labels init [--empty] [--force]` | Seed taxonomy YAML with optional starter categories (`--empty` for blank slate) |
| `labels list [--json]` | Print pack hash, safety switches, and categories |
| `labels add/set/enable/disable/remove` | Add, edit, toggle, or delete categories in `taxonomy.yaml` |
| `labels ensure` | Create missing Gmail labels |
| `labels strip NAME [--if OTHER]` | Remove a Gmail label from messages |
| `classify --eml FILE` | Classify a local `.eml` |
| `classify --id GMAIL_ID --apply` | Classify one Gmail id |
| `sync / run` | History or `--full` batch |
| `serve` | Daemon |
| `review` | List `待复核`; `--id … --accept|--spam [--apply]` |
| `eval` | Golden `.eml` report |

`--dump-request` on `classify` prints the JSON posted to the Decision / System One endpoint (no network if you only dump).

## Environment

| Variable | Meaning |
| --- | --- |
| `DECISION_ENDPOINT` | Decision / System One endpoint URL (`/v1/systemone` or `/v1/decisions`; default `http://127.0.0.1:8000/v1/systemone`). Legacy `STARTLUX_ENDPOINT` / `TYPESAFE_ENDPOINT` aliases also work. |
| `DECISION_API_KEY` | Optional Bearer token (required if your endpoint enforces auth). Pair with `DECISION_ENDPOINT` (or pair legacy `STARTLUX_*` / `TYPESAFE_*` variables for the same server; see pairing rules below). |
| `DECISION_MODEL` | Model ID to send (required on multi-model endpoints). Legacy `STARTLUX_MODEL` alias also works. |
| `DECISION_THINK_MODE` | Optional think mode (`auto` \| `never` \| `always`). Legacy `STARTLUX_THINK_MODE` alias also works. |
| `DECISION_GATE` | Optional confidence gate in `[0, 1]`. Legacy `STARTLUX_GATE` alias also works. |
| `DECISION_THINK_BUDGET` | Optional max thought tokens. Legacy `STARTLUX_THINK_BUDGET` alias also works. |
| `DECISION_MIX` | Optional readout mix in `[0, 1]`. Legacy `STARTLUX_MIX` alias also works. |
| `DECISION_TIMEOUT` | HTTP timeout for decision calls (default `180s`). Legacy `STARTLUX_TIMEOUT` alias also works. |
| `MAILBOX_LABELER_REQUIRE_DECISION_ENDPOINT` | Set `true` (used by `docker-compose.yml`) to require an explicit endpoint variable and fail fast instead of using `http://127.0.0.1:8000/v1/systemone`. |
| `MAILBOX_LABELER_MODE` | `standalone` \| `imap` \| `auto` (default `auto`) |
| `MAILBOX_LABELER_PACK_MODE` | `compact` (default, 5Q `choice` ~4× faster) \| `full` (13Q per-label `noul`) |
| `MAILBOX_LABELER_CONCURRENCY` | Parallel classification workers in `sync` (default `8`) |
| `MAILBOX_LABELER_BODY_MODE` | `rendered` (default, HTML DOM text) \| `text` (plain-first) \| `raw_html` |
| `MAILBOX_LABELER_BODY_MAX_CHARS` | Max body characters sent to the model (default `3000`, max `12000`) |
| `MAILBOX_LABELER_INCLUDE_AUTH` | `true` (default) \| `false` — include SPF/DKIM/DMARC/ESP/forwarding/link-domain signals |
| `MAILBOX_LABELER_CONFIG_DIR` | Taxonomy + standalone OAuth JSON |
| `MAILBOX_LABELER_DATA_DIR` | SQLite |
| `MAILBOX_LABELER_LISTEN` | `serve` bind (default `:8080`) |
| `MAILBOX_LABELER_POLL` | Sync poll interval (default `5s`; `0` = hooks/IDLE only) |
| `MAILBOX_LABELER_WEBHOOK_TOKEN` | Bearer / `?token=` / `X-Mailbox-Labeler-Token` |
| `GMAIL_PUBSUB_TOPIC` | Standalone only: `projects/…/topics/…` for `users.watch` |
| `IMAP_HOST` | IMAP mode: `host[:port]` (default port `993` for TLS, `143` for STARTTLS) |
| `IMAP_USER` | IMAP mode: login username / email |
| `IMAP_PASS` | IMAP mode: password / App Password / 授权码 |
| `IMAP_TLS` | `tls` (default) \| `starttls` \| `insecure` |
| `IMAP_INBOX` | Mailbox to sync (default `INBOX`) |
| `IMAP_SPAM_MAILBOX` | Optional spam folder override (auto-detected via `\Junk`) |
| `IMAP_LABEL_MODE` | `auto` (default) \| `copy` \| `move` |
| `IMAP_LABEL_PREFIX` | Optional folder prefix (e.g. `Labels/` or `Mailbox-Labeler/`) |
| `IMAP_IDLE` | `true` (default) \| `false` — enable real-time `IDLE` watcher in `serve` |

### Endpoint & API Key Pairing Rules

Always prefer explicit matching pairs (`DECISION_ENDPOINT` + `DECISION_API_KEY`, or legacy `STARTLUX_ENDPOINT` + `STARTLUX_API_KEY`, or `TYPESAFE_ENDPOINT` + `TYPESAFE_API_KEY`):

- **Same server:** If `DECISION_ENDPOINT` is set without `DECISION_API_KEY`, a legacy key (`STARTLUX_API_KEY` or `TYPESAFE_API_KEY`) is reused only when the configuration establishes the same `scheme://host:port` (either via a matching legacy endpoint variable, or when `DECISION_ENDPOINT` targets the default `http://127.0.0.1:8000` origin).
- **Different server:** A legacy key bound to a different endpoint host/port/scheme is never sent to `DECISION_ENDPOINT`.
- **Ambiguous unbound/bare key:** If a non-default `DECISION_ENDPOINT` is set without `DECISION_API_KEY` while an unbound legacy key or bare `.env` key line (`TYPESAFE_API_KEY`) is present, Mailbox-Labeler fails fast with an actionable error asking you to set `DECISION_API_KEY` (or unset the legacy key) rather than leaking the token or silently failing with HTTP 401.

## Review queue

Gray-zone safety, vetoed spam, or “no life label fired” set `待复核`. List:

```bash
go run ./cmd/mailbox-labeler review --limit 50
```

Mark locally and optionally write Gmail:

```bash
go run ./cmd/mailbox-labeler review --id MESSAGE_ID --accept --apply
go run ./cmd/mailbox-labeler review --id MESSAGE_ID --spam --apply
```

## Tests

```bash
go test ./...
go run ./cmd/mailbox-labeler eval
```

Fixtures live in `testdata/eml` and `testdata/golden.jsonl`.
