# Design

MailboxBoy is a personal Gmail classifier. Jev judges categories from a frozen JSON state; Go owns safety, thresholds, and Gmail writes.

## Goals

- Classify mixed Chinese/English mail into **life categories**, not only spam
- Keep the taxonomy in YAML the owner can edit without code
- Send **one** TypeSafe System One request per message (Noul + Score together)
- Apply a **Go if-else safety gate** before life labels
- Stay local-first: SQLite + XDG config, optional Docker daemon
- Never commit Gmail tokens or TypeSafe keys

## Non-goals

- Sending mail
- A hosted multi-user product
- Replacing Gmail’s own spam model as the only signal (Gmail SPAM is skipped on ingest)
- Direct Gmail webhooks (Gmail only pushes through Cloud Pub/Sub)

## Architecture

```mermaid
flowchart TD
  inbox[Gmail INBOX] --> fetch[gmailx Fetch raw RFC822]
  fetch --> mail[mail.ParseEML]
  mail --> build[classify.BuildRequest]
  yaml[taxonomy.yaml] --> pack[Question pack + pack version]
  pack --> build
  build --> schema[JSON Schema validate]
  schema --> jev["POST api.typesafe.ai/v1/systemone jev-1.13.0"]
  jev --> policy[policy.Decide]
  policy --> store[(SQLite mailbox.db)]
  policy --> apply[gmailx Apply labels]
```

Packages:

| Package | Role |
| --- | --- |
| `cmd/mailboxboy` | CLI: auth, labels, classify, sync, serve, review, eval |
| `internal/taxonomy` | YAML document, validation, pack version hash |
| `internal/classify` | Assemble state + questions, call Jev |
| `internal/policy` | Safety gate, multi-label, score → single Gmail name |
| `internal/typesafe` | HTTP client, retry, request/response types |
| `internal/gmailx` | OAuth, history, labels, Pub/Sub push parse, `users.watch` |
| `internal/store` | SQLite records + `history_id` cursor |
| `internal/mail` | RFC822 parse, quote stripping, List-Unsubscribe |
| `internal/config` | XDG paths, dotenv |

## Classification pipeline

1. **Ingest** — Gmail `messages.get format=raw`, skip if the message already has `SPAM`.
2. **State** — From, to, subject, date, body (capped at 12 000 chars), snippet, unsubscribe flag, owner note, taxonomy terms.
3. **Questions** — Enabled safety rules and labels become Jev questions:
   - `noul` (yes/no probability) for spam, fraud, and life labels
   - `score` (ordered levels) for notice intensity
4. **Validate** — Request must match `schemas/systemone-request.v1.json` before POST.
5. **Policy** — Go, not Jev, decides Gmail writes.

Default model: **`jev-1.13.0`**. Endpoint: `https://api.typesafe.ai/v1/systemone`.

Instructions sent to Jev are English wrappers around the user’s Chinese/English descriptions (`taxonomy.<id>.description`). Jev does not see Gmail label names; those exist only in YAML `gmail:` fields.

## Safety gate

Evaluated **before** life labels:

1. If spam or fraud noul ≥ threshold **and** `dump_to_gmail_spam`, dump to Gmail `SPAM`, remove `INBOX`, stop life labels. Fraud also applies `安全`.
2. Known sender or campus domain **vetoes** auto-dump → `待复核`.
3. Gray zone (`gray_min` ≤ noul < threshold) → `待复核`, then continue with life labels.
4. If no life label crosses its threshold (and score level 0 has no Gmail name) → `待复核`.

Spam/fraud can be toggled with `mailboxboy safety spam|fraud on|off` without deleting their definitions.

## Life labels

Noul labels apply independently when `noul ≥ threshold` (default 0.65; `待回复` is 0.7).

Score `notice_level` maps to **one** Gmail name (not a stack):

| Level | Gmail |
| --- | --- |
| 0 例行 | none |
| 1 重要 | `通知/重要` |
| 2 紧急 | `通知/紧急` only |

Low score confidence forces level 0. Empty `gmail` on a score level means “classify only, do not write Gmail”.

Built-in noul IDs: `campus`, `finance`, `work`, `personal`, `shopping`, `travel`, `logistics`, `verification`, `newsletter`, `needs_reply`.

## Pack version

`Document.PackVersion()` is SHA-256 of safety + labels + owner (first 8 bytes hex). SQLite skips a message when the stored pack matches, so taxonomy edits retrigger classification.

## Gmail sync

- Cursor: SQLite `meta.history_id`.
- Incremental: `users.history.list` `messageAdded` since the cursor.
- `--full`: latest INBOX ids (Gmail page size max 500).
- `serve` with no cursor: **from now** (profile history id), no backfill.
- Expired history: fall back to a recent INBOX list of `--max` messages.

OAuth is a Desktop client (`installed`) with scope `gmail.modify`. Redirect is `http://localhost:<port>/` because Google’s Desktop JSON lists `http://localhost`, not `127.0.0.1`. Access tokens are persisted on refresh so a Docker process can run for days.

## Serve daemon

`mailboxboy serve` (Compose `CMD`):

- HTTP `:8080` — `GET /healthz`, `GET /status`, `POST /hooks/sync`, `POST /hooks/gmail`
- Poll Gmail history every `MAILBOXBOY_POLL` (default 5s)
- Optional `GMAIL_PUBSUB_TOPIC` → `users.watch` (renewed daily). Gmail publishes to Pub/Sub; a **push subscription** must POST to `/hooks/gmail`
- Webhook returns 204 immediately and kicks the same sync loop (no overlapping classify in the loop goroutine)
- `--apply` is **on** by default; `--no-apply` is dry-run

## Storage and paths

| Path | Default |
| --- | --- |
| Config | `$MAILBOXBOY_CONFIG_DIR` or `~/.config/mailboxboy` |
| Data | `$MAILBOXBOY_DATA_DIR` or `~/.local/share/mailboxboy` |
| Taxonomy | `taxonomy.yaml` |
| OAuth | `credentials.json`, `token.json` |
| DB | `mailbox.db` |

`.env` is loaded from the working directory (walk up) and the config dir. A lone `apikey_…` line is accepted as `TYPESAFE_API_KEY`.

## Privacy

Every classified message’s From/Subject/body snippet and body text (truncated) are sent to TypeSafe. Do not enable this on mail you are not allowed to share with that API. Secrets must stay on the host (`config/`, `.env`); they are gitignored and excluded from the Docker build context.
