<div align="center">

# 📬 Mailbox-Labeler

**Agent-First Personal Mail Classifier & Labeler**

*Works with any **Decision / System One** (`/v1/decisions`, `/v1/systemone`) API · Built-in **MCP Server** & **Agent Skill** · Zero-OAuth **IMAP** + **Gmail API***

**English** | [简体中文](README.zh-CN.md)

[![Go](https://img.shields.io/badge/Go-1.24+-00ADD8?logo=go&logoColor=white)](go.mod)
[![MCP](https://img.shields.io/badge/MCP-Stdio%20Server-6E56CF)](skills/mailbox-labeler/references/mcp-tools.md)
[![Agent Skill](https://img.shields.io/badge/Agent-Skill%20Ready-10B981)](skills/mailbox-labeler/SKILL.md)
[![Decision / System One](https://img.shields.io/badge/API-Decision%20%2F%20System%20One-F59E0B)](#key-capabilities)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

</div>

---

**Mailbox-Labeler** is designed to be operated by **AI agents** (via **MCP** or an installable **Agent Skill**) rather than manual clicking. It classifies mixed English/Chinese emails into your personal taxonomy through **any Decision / System One compatible endpoint** (`/v1/decisions` or `/v1/systemone`, self-hosted or remote), while deterministic Go policy controls safety gates, anti-fraud authentication checks, review routing, and mailbox writes.

- **Works with any Decision / System One API:** Connects to any server implementing the structured Decision (`/v1/decisions`) or System One (`/v1/systemone`) protocol (`noul`, `choice`, `score`) — bring your own self-hosted deployment or remote endpoint.
- **No send, no delete, unread-safe:** Never sends or deletes mail; IMAP reads always use `BODY.PEEK[]` so unread flags stay untouched.
- **Any email provider, zero GCP/OAuth pain:** Use standard **IMAP** with an App Password / 授权码 (Gmail, QQ, 163/126, iCloud, Fastmail, Proton Bridge, self-hosted) or **standalone Gmail API OAuth**.
- **Built for AI Agents:** Ships a zero-dependency **MCP stdio server (`mailbox-labeler mcp`)**, structured **`--json` CLI**, installable **`skills/mailbox-labeler/SKILL.md`**, and a dedicated [**Agent Operating Guide**](docs/agent.md).

---

## ⚡ One-Click Agent Setup Prompt

Copy and paste this prompt to your AI coding assistant (Claude Code, Codex, Cursor, Antigravity, OpenCode, etc.) to have it install, configure, dry-run, and connect Mailbox-Labeler safely for you:

```text
Clone https://github.com/TennousuAthena/Mailbox-Labeler (or use the local checkout) and set up Mailbox-Labeler for my inbox by strictly following docs/agent.md and skills/mailbox-labeler/SKILL.md:

1. Build the binary (`make build`) and verify `make test` passes.
2. Ask me for my Decision / System One API endpoint (`/v1/systemone` or `/v1/decisions`), model ID, and whether an API key is needed, then confirm connectivity.
3. Ask me whether to use IMAP mode (recommended: App Password / 授权码, works with Gmail/QQ/163/iCloud/Fastmail) or standalone Gmail OAuth, then guide me to place credentials safely in `.env` — NEVER print, echo, or commit secrets.
4. Initialize `taxonomy.yaml` (`labels init` for the optional starter categories or `labels init --empty` for a blank slate), review and customize the categories/labels with me (keep, rename, edit, remove, or add my own), and set safe tag-only mode first (`mailbox-labeler safety spam dump off` and `mailbox-labeler safety fraud dump off`).
5. Verify connectivity via `./bin/mailbox-labeler status --json`, then run a dry-run on my latest 20 emails (`./bin/mailbox-labeler sync --max 20 --json`) and show me a clean summary table before asking whether to `--apply` labels or register `mailbox-labeler mcp`.
```

---

## 🤖 Use as an Agent Skill or MCP Server

### Option 1: Install as an Agent Skill

This repository packages a ready-to-use Skill at [`skills/mailbox-labeler/SKILL.md`](skills/mailbox-labeler/SKILL.md) (with MCP tool reference in [`skills/mailbox-labeler/references/mcp-tools.md`](skills/mailbox-labeler/references/mcp-tools.md)):

```bash
# Install via the skills CLI
npx skills add TennousuAthena/Mailbox-Labeler

# Or symlink/copy skills/mailbox-labeler into your agent's skills directory
```

### Option 2: Connect the Built-in MCP Server (`mailbox-labeler mcp`)

Build the binary (`make build`) and register `mailbox-labeler mcp` in Claude Desktop, Cursor, Claude Code, Codex, or any MCP-compatible host:

```json
{
  "mcpServers": {
    "mailbox-labeler": {
      "command": "/absolute/path/to/Mailbox-Labeler/bin/mailbox-labeler",
      "args": ["mcp"]
    }
  }
}
```

> Put your `.env` in `~/.config/mailbox-labeler/.env` (or set `MAILBOX_LABELER_CONFIG_DIR`) so credentials stay outside the MCP JSON config.

#### Exposed MCP Tools

| Tool | Mode | Description |
| --- | --- | --- |
| `mailbox_status` | Read-only | Inspect backend connectivity, decision endpoint/model, taxonomy pack hash, and SQLite stats (redacts all secrets) |
| `mailbox_labels_list` | Read-only | Read `taxonomy.yaml` safety switches, thresholds, owner hints, and labels |
| `mailbox_labels_manage` | Mutating | `init` (starter or `empty`), `ensure` remote folders/labels, `add`/`set`/`enable`/`disable`/`remove`/`replace` categories, `owner` hints, or toggle `safety` (`enabled` / `dump_to_gmail_spam`) |
| `mailbox_sync` | Dry-run default | Incremental, `--since` (`7d`, `60d`, `YYYY-MM-DD`), or `--full` classification; set `apply: true` to write labels |
| `mailbox_classify` | Dry-run default | Classify a single message ID or local `.eml` with full auth signals, model answers, and policy decision |
| `mailbox_review_list` | Read-only | Inspect messages flagged `待复核` with spam/fraud probabilities and policy notes |
| `mailbox_review_resolve` | Mutating | Resolve a reviewed email as `accept` (keep & strip `待复核`) or `spam` |

For the complete agent contract, CLI `--json` schemas, and tuning knobs, read **[`docs/agent.md`](docs/agent.md)** and **[`AGENTS.md`](AGENTS.md)**.

---

## ✨ Key Capabilities

| Capability | Details |
| --- | --- |
| **Dual Mailbox Backends** | **`imap`** (zero-OAuth App Password / 授权码, auto `X-GM-EXT-1` multi-label on Gmail, RFC 2971 `ID` for 163/126, RFC 6154 `\Junk` discovery, `copy`/`move` modes, real-time `IDLE` push) & **`standalone`** (Google Gmail API Desktop OAuth + optional Pub/Sub `users.watch`). |
| **Decision / System One API Compatible** | Works with any endpoint implementing the structured **Decision (`/v1/decisions`)** or **System One (`/v1/systemone`)** protocol (`noul`, `choice`, `score`), regardless of model runtime or hosting setup. Default **`compact`** pack uses `choice.category` to compress 13 questions down to 5 (**~4× faster**), with optional `full` 13Q mode. |
| **Anti-Fraud `email.auth` & DOM Renderer** | Decodes UTF-8, `Windows-1252`, `GBK/GB18030`, and `Big5`; renders HTML DOM to clean readable text (stripping CSS/hidden preheaders/1×1 trackers); extracts `SPF`/`DKIM`/`DMARC`, organizational-domain DKIM alignment, `Reply-To` mismatch, ESP (`SendGrid`, `SES`, `Salesforce`, etc.), forwarding (`Cloudflare Email Routing`, `SRS`), and link domains to crush phishing false positives. |
| **3-Stage IMAP Batch Pipeline** | `FetchBatch(16)` (`UID FETCH BODY.PEEK[]`) → parallel classification workers (default 8) → grouped `ApplyBatch(8)` (`UID COPY` per label on Gmail) with immediate SQLite checkpointing and instant resumability. |
| **Deterministic Go Safety Gate** | Go—not the model—enforces thresholds, `known_senders`/`campus_domains` vetoes, tag-only `dump_to_gmail_spam: false` mode, and the `待复核` review queue. |

---

## 🏗 Architecture

```mermaid
flowchart LR
  agent["AI Agent / MCP / Skill"] -->|stdio MCP or --json CLI| app["Mailbox-Labeler (Go)"]
  mb["IMAP / Gmail API"] -->|BODY.PEEK FetchBatch| parse["Charset + HTML DOM + email.auth"]
  parse --> req["Compact 5Q / Full 13Q + JSON Schema"]
  req --> model["Decision / System One API (/v1/decisions or /v1/systemone)"]
  model --> gate["Deterministic Go Policy Gate"]
  gate --> db[("SQLite Cache & Cursor")]
  gate -->|ApplyBatch UID COPY| mb
```

---

## 🚀 Manual Quick Start (CLI / Docker)

<details>
<summary>Expand CLI & Docker Compose commands</summary>

### Prerequisites
- Go 1.24+
- Any **Decision / System One** compatible endpoint (`/v1/decisions` or `/v1/systemone`, self-hosted or remote)
- An IMAP account with App Password / 授权码 (or Google Desktop OAuth `credentials.json` for `standalone` mode)

### Build & Run (IMAP Mode)
```bash
cp .env.example .env
# Edit .env with IMAP_HOST, IMAP_USER, IMAP_PASS, DECISION_ENDPOINT, DECISION_MODEL (and DECISION_API_KEY if required)

make check
make build

./bin/mailbox-labeler labels init
./bin/mailbox-labeler safety spam dump off
./bin/mailbox-labeler safety fraud dump off
./bin/mailbox-labeler status --json
./bin/mailbox-labeler sync --max 20 --json            # safe dry-run
./bin/mailbox-labeler labels ensure
./bin/mailbox-labeler sync --since 7d --apply --json  # resumable backfill
./bin/mailbox-labeler serve                           # continuous daemon (:8080 + IMAP IDLE)
```

### Docker Compose
See [`docs/deploy.md`](docs/deploy.md) for host volume layout (`./config`, `./data`, `.env`) and always-on deployment.

</details>

---

## 📁 Project Structure

```text
Mailbox-Labeler/
├── AGENTS.md                         # Auto-discovered rules & entrypoints for coding agents
├── Makefile                          # build, test, test-race, vet, fmt, check
├── skills/
│   └── mailbox-labeler/
│       ├── SKILL.md                  # Installable Agent Skill definition
│       └── references/mcp-tools.md   # MCP server config & tool schemas
├── cmd/mailbox-labeler/                   # CLI commands, serve daemon, and built-in MCP server
├── internal/
│   ├── mailbox/                      # Provider-agnostic mailbox & batch interfaces
│   ├── imapx/                        # IMAP client, batch fetch/apply, RFC 2971 ID, IDLE
│   ├── gmailx/                       # Standalone Gmail API OAuth & Pub/Sub backend
│   ├── mail/                         # MIME charset decoding, HTML DOM renderer, email.auth
│   ├── classify/                     # Compact (5Q) & full (13Q) request builder & runner
│   ├── policy/                       # Deterministic Go safety gate & label policy
│   ├── typesafe/                     # Decision / System One API client & schema validator
│   ├── taxonomy/                     # YAML taxonomy parser & pack version hash
│   ├── store/                        # SQLite classification cache & isolated sync cursors
│   └── config/                       # XDG paths, mode resolution, tuning env vars
├── configs/                          # Embedded default taxonomy YAML
├── schemas/                          # Frozen JSON Schemas for decision I/O
├── docs/
│   ├── agent.md                      # Dedicated operating manual for AI Agents & MCP
│   ├── design.md                     # Architecture, pipeline, and safety policy
│   ├── usage.md                      # CLI & environment variable reference
│   └── deploy.md                     # Docker Compose deployment guide
└── testdata/                         # Synthetic .eml fixtures & golden eval set
```

---

## 🔒 Security & Privacy

- **Self-Hostable / Local-Capable:** Pointing `DECISION_ENDPOINT` at a self-hosted local Decision / System One endpoint keeps all email content on your own machine.
- **Zero Secret Commits:** `.env`, `credentials.json`, `token.json`, and `mailbox.db` are strictly gitignored and excluded from Docker images.
- **Non-Destructive by Design:** Mailbox-Labeler has no send or delete APIs, preserves unread status via `BODY.PEEK[]`, and defaults MCP/CLI sync calls to dry-run (`apply=false`).

## 📄 License

Licensed under the [MIT License](LICENSE).
