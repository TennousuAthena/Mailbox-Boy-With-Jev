# Deploy

Mailbox-Labeler is meant to run as a single Compose service on a machine you control. The image contains **only the binary**. Taxonomy, credentials, optional OAuth tokens, and SQLite stay on the host.

## What to copy

Never bake these into the image or commit them:

| Host file | Role |
| --- | --- |
| `.env` | `MAILBOX_LABELER_MODE=imap`, `IMAP_HOST`, `IMAP_USER`, `IMAP_PASS`, `DECISION_ENDPOINT`, `DECISION_MODEL`, and optional `DECISION_API_KEY` |
| `config/credentials.json` | Standalone mode only: Gmail Desktop OAuth client |
| `config/token.json` | Standalone mode only: User refresh token (`mailbox-labeler --mode standalone auth`) |
| `config/taxonomy.yaml` | Categories |
| `data/mailbox.db` | Optional; keeps sync cursor and review rows |

In **IMAP mode**, no browser OAuth step or `credentials.json`/`token.json` is needed — put `IMAP_HOST`, `IMAP_USER`, and `IMAP_PASS` in `.env` and start Compose directly. In **standalone mode**, authorize on a laptop first, then copy `token.json` (the daemon cannot complete the localhost OAuth bounce by itself).

## Layout on the server

Example layout on a Linux host: `user@host:~/App/Mailbox-Labeler`.

```text
Mailbox-Labeler/
  Dockerfile
  docker-compose.yml
  .env                 # gitignored
  config/
    credentials.json
    token.json
    taxonomy.yaml
  data/
    mailbox.db         # optional
```

`docker-compose.yml` mounts `./config` → `/config` and `./data` → `/data`, and sets:

- `MAILBOX_LABELER_LISTEN=:8080`
- `MAILBOX_LABELER_POLL=5s`
- `MAILBOX_LABELER_REQUIRE_DECISION_ENDPOINT=true` (fails fast before serving `/healthz` unless `.env` sets `DECISION_ENDPOINT`, `STARTLUX_ENDPOINT`, or `TYPESAFE_ENDPOINT`)
- `TZ=${TZ:-UTC}`
- `restart: unless-stopped`

Set `DECISION_ENDPOINT` (and optional `DECISION_API_KEY` / `DECISION_MODEL`) explicitly in `.env` — prefer an `https://` URL for remote endpoints, or `http://host.docker.internal:8000/v1/systemone` only when targeting a trusted Decision / System One server on the same Docker host. Legacy `STARTLUX_ENDPOINT` / `TYPESAFE_ENDPOINT` values in `.env` also continue to work.

The container user is uid **1000**. Host files should be owned by that uid (typically the first non-root Linux user). If the bind mount is root-owned, set `user: "0:0"` in Compose.

## Bring-up

On the laptop (after `auth` + `labels init`):

```bash
mkdir -p config data
cp .env.example .env   # then edit
cp ~/.config/mailbox-labeler/{credentials.json,token.json,taxonomy.yaml} ./config/
cp ~/.local/share/mailbox-labeler/mailbox.db ./data/   # optional (stop local mailbox-labeler first)

rsync -az --exclude '.git' --exclude '.env' ./ user@server:~/App/Mailbox-Labeler/
rsync -az .env user@server:~/App/Mailbox-Labeler/.env
rsync -az config/ user@server:~/App/Mailbox-Labeler/config/
rsync -az data/ user@server:~/App/Mailbox-Labeler/data/
```

On the server:

```bash
cd ~/App/Mailbox-Labeler
chmod 700 config data
chmod 600 config/token.json config/credentials.json .env
docker compose up -d --build
docker compose ps
curl -sS http://127.0.0.1:8080/healthz
curl -sS http://127.0.0.1:8080/status
docker compose logs -f
```

Healthcheck: `wget` to `/healthz` every 30s, start period 20s.

Published port: `8080`. Restrict it to LAN or localhost if the host is exposed.

## Behaviour after start

1. Ensures Gmail labels from the taxonomy.
2. If SQLite already has `history_id`, only **new** `messageAdded` events are classified.
3. If the database is empty, the cursor is set to **now** (no 500-message backfill).
4. Each new INBOX message is classified by the configured Decision / System One endpoint and labels are applied (`serve` defaults to `--apply`).

Kick without waiting for the poll:

```bash
curl -X POST http://127.0.0.1:8080/hooks/sync
```

With `MAILBOX_LABELER_WEBHOOK_TOKEN`:

```bash
curl -X POST "http://127.0.0.1:8080/hooks/sync?token=YOUR_TOKEN"
```

## Optional Gmail push

Gmail cannot POST to an arbitrary URL. Instant push requires Google Cloud Pub/Sub:

1. Create topic `gmail-mailbox-labeler`.
2. Grant `gmail-api-push@system.gserviceaccount.com` publisher on that topic.
3. Push-subscribe the topic to `https://your-host/hooks/gmail?token=YOUR_TOKEN` (HTTPS required).
4. Set on the container:
   - `GMAIL_PUBSUB_TOPIC=projects/PROJECT_ID/topics/gmail-mailbox-labeler`
   - `MAILBOX_LABELER_WEBHOOK_TOKEN=YOUR_TOKEN`
5. Restart. Logs should show `gmail watch registered; expires …` (watch is renewed daily; Gmail watches last about seven days).

Polling remains the fallback. A 5s poll is enough for a personal inbox if you skip Pub/Sub.

## Update

```bash
rsync -az --exclude '.git' --exclude '.env' --exclude 'config/' --exclude 'data/' \
  ./ user@server:~/App/Mailbox-Labeler/
ssh user@server 'cd ~/App/Mailbox-Labeler && docker compose up -d --build'
```

Keep `config/` and `data/` on the server; do not `--delete` them. If upgrading from an older `docker-compose.yml` that defaulted to `host.docker.internal:8000`, make sure `.env` explicitly sets `DECISION_ENDPOINT` (or `STARTLUX_ENDPOINT`) so startup validation succeeds.

## Backup

- `config/token.json` — re-auth if lost
- `data/mailbox.db` — history cursor, review notes, and IMAP copy mappings. Stop Mailbox-Labeler before copying `mailbox.db`, or take a consistent online snapshot with `sqlite3 data/mailbox.db ".backup data/mailbox.backup.db"` so no transaction is in flight.
- `config/taxonomy.yaml` — your category text

## Logs and failure

```bash
docker compose logs --tail 100
```

Common cases:

| Symptom | Likely cause |
| --- | --- |
| `gmail token missing` | `config/token.json` not mounted or wrong mode |
| `401 Unauthorized` from decision server | `DECISION_API_KEY` (or legacy `STARTLUX_API_KEY`) missing or invalid in `.env` |
| `No label or Classification Label updates` | Empty decision; current builds skip empty `messages.modify` |
| Watch errors, poll still works | Pub/Sub topic/IAM; safe to ignore if poll is enough |
| Permission denied on `token.json` | uid 1000 cannot write refreshed tokens |

## Local Compose (no remote)

```bash
export MAILBOX_LABELER_CONFIG="$HOME/.config/mailbox-labeler"
export MAILBOX_LABELER_DATA="$HOME/.local/share/mailbox-labeler"
docker compose up -d --build
```

Requires Docker Engine. The image is `mailbox-labeler:local`.
