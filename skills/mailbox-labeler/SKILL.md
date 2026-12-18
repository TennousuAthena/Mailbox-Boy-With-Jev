---
name: mailbox-labeler
description: >
  Operate Mailbox-Labeler to classify, label, triage, and review personal emails using any
  Decision / System One (/v1/decisions, /v1/systemone) compatible endpoint over IMAP (Gmail, QQ, 163, iCloud, Fastmail, etc.) or Gmail OAuth API.
  Use when the user asks to organize their inbox, classify emails, set up automated mail labeling,
  triage spam/phishing safely, manage email taxonomy labels, backfill historical emails, inspect
  the review queue, or connect Mailbox-Labeler via CLI or MCP.
  触发场景：整理邮箱、邮件分类、自动打标签、反垃圾/反诈骗筛选、配置 Mailbox-Labeler、查看待复核邮件、通过 MCP 管理邮箱。
---

# Mailbox-Labeler Agent Skill

Mailbox-Labeler is an **agent-first personal mail classifier** written in Go. Any **Decision / System One** (`/v1/decisions` or `/v1/systemone`) compatible endpoint scores safety and category questions; deterministic Go policy owns thresholds, review routing, and mailbox writes.

Read [references/mcp-tools.md](references/mcp-tools.md) for full MCP tool schemas and client configs, and [docs/agent.md](../../docs/agent.md) for the complete Agent Operating Manual.

## Non-Negotiable Safety Rules

1. **Never send or delete emails.** Mailbox-Labeler has no send or delete capability; do not bypass it with external scripts.
2. **Never disturb unread status.** IMAP fetching uses `BODY.PEEK[]`; keep it that way.
3. **Never expose secrets.** Never echo, log, summarize, or commit `.env`, `IMAP_PASS`, `DECISION_API_KEY`, `STARTLUX_API_KEY`, `TYPESAFE_API_KEY`, `credentials.json`, `token.json`, or `mailbox.db`.
4. **Dry-run before first write.** Always run `mailbox_sync` with `apply: false` (or `mailbox-labeler sync --max 20 --json` without `--apply`) first and show the user a summary before applying labels.
5. **Tag-only safety during initial backfills.** Disable auto-spam dumping (`mailbox-labeler safety spam dump off && mailbox-labeler safety fraud dump off`) before large backfills so flagged messages stay in `INBOX` tagged `待复核` until the user verifies precision.

## Choose Your Interface

- **MCP mode (preferred when connected):** Start `mailbox-labeler mcp` (stdio JSON-RPC 2.0) and call the 7 typed tools:
  - `mailbox_status`
  - `mailbox_labels_list`
  - `mailbox_labels_manage`
  - `mailbox_sync`
  - `mailbox_classify`
  - `mailbox_review_list`
  - `mailbox_review_resolve`
- **CLI mode (for shell agents):** Append `--json` to `status`, `labels list`, `sync`, `classify`, and `review` for structured output.

## Onboarding Workflow (First-Time Setup)

Follow this exact sequence when a user asks you to set up Mailbox-Labeler:

### 1. Build or Locate the Binary
```bash
go build -o ./bin/mailbox-labeler ./cmd/mailbox-labeler
```
Verify with `./bin/mailbox-labeler --help`.

### 2. Configure Decision / System One Endpoint
Ask the user for their Decision / System One compatible endpoint (`DECISION_ENDPOINT`, supporting `/v1/systemone` and `/v1/decisions`; defaults to `http://127.0.0.1:8000/v1/systemone`):
- Confirm reachability and model ID (`DECISION_MODEL`, required on multi-model endpoints).
- If the endpoint enforces Bearer authentication, ask the user to put `DECISION_API_KEY` in `.env` (never ask them to paste secrets into public logs if they can edit `.env` directly).

### 3. Choose Mailbox Backend & Configure `.env`
Ask the user which mode they prefer:
- **IMAP mode (`MAILBOX_LABELER_MODE=imap`, recommended — zero OAuth/GCP setup):**
  - Copy `.env.example` to `.env` if absent.
  - Set `IMAP_HOST`, `IMAP_USER`, and `IMAP_PASS` (App Password / 授权码).
  - Common hosts: Gmail `imap.gmail.com:993`, QQ `imap.qq.com:993`, 163 `imap.163.com:993`, iCloud `imap.mail.me.com:993`, Fastmail `imap.fastmail.com:993`.
- **Standalone Gmail OAuth (`MAILBOX_LABELER_MODE=standalone`):**
  - User places Desktop OAuth `credentials.json` in `~/.config/mailbox-labeler/credentials.json` and runs `mailbox-labeler --mode standalone auth`.

### 4. Initialize Taxonomy & Verify Safely
```bash
./bin/mailbox-labeler labels init
./bin/mailbox-labeler safety spam dump off
./bin/mailbox-labeler safety fraud dump off
./bin/mailbox-labeler status --json
```
Confirm `backend_connected: true`, `taxonomy != null`, and `spam_dump_to_spam: false` / `fraud_dump_to_spam: false`.

### 5. Dry-Run & Review With User
```bash
./bin/mailbox-labeler sync --max 20 --json
```
Present a concise table of `(From, Subject, Labels, NeedsReview)` to the user. Adjust `taxonomy.yaml` (`owner.known_senders`, `owner.campus_domains`, label descriptions/thresholds) if anything looks off.

### 6. Apply Labels & Ongoing Operation
Once the user approves:
```bash
./bin/mailbox-labeler labels ensure
./bin/mailbox-labeler sync --max 20 --apply --json
# Optional historical backfill (resumable via SQLite pack_version):
./bin/mailbox-labeler sync --since 7d --apply --json
# Optional continuous daemon (IMAP IDLE + poll + HTTP /healthz):
./bin/mailbox-labeler serve
```

## Review Queue Triage

When the user asks to inspect uncertain/flagged emails:
1. Call `mailbox_review_list` (or `mailbox-labeler review --limit 30 --json`).
2. Group items by sender/pattern and show `spam_score`, `fraud_score`, `labels`, and `notes`.
3. Only after user confirmation, resolve each item via `mailbox_review_resolve` (`resolution: "accept"` or `"spam"`, `apply: true`) or `mailbox-labeler review --id <ID> --accept|--spam --apply`.

## Performance & Accuracy Knobs

| Env Var | Default | Guidance |
| --- | --- | --- |
| `MAILBOX_LABELER_PACK_MODE` | `compact` | `compact` (5 questions via `choice`, ~4× faster) vs `full` (13 independent `noul` questions). |
| `MAILBOX_LABELER_BODY_MODE` | `rendered` | `rendered` (HTML DOM text, best accuracy) \| `text` \| `raw_html`. |
| `MAILBOX_LABELER_BODY_MAX_CHARS` | `3000` | Lower to `1500` for ~1.6× faster large historical backfills. |
| `MAILBOX_LABELER_INCLUDE_AUTH` | `true` | Extracts SPF/DKIM/DMARC, alignment, ESP, forwarding, and link domains — keep `true` to prevent fraud false positives. |
| `MAILBOX_LABELER_CONCURRENCY` | `8` | Parallel classification workers paired with 16-msg IMAP `FetchBatch` and grouped `ApplyBatch`. |
