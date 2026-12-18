# AGENTS.md — MailboxBoy

MailboxBoy is an **agent-first personal mail classifier** (Go 1.24+) compatible with any **Decision / System One** (`/v1/decisions`, `/v1/systemone`) endpoint over IMAP or Gmail OAuth API, with a built-in MCP stdio server (`mailboxboy mcp`) and installable Agent Skill (`skills/mailboxboy/SKILL.md`).

## Key Agent Entrypoints

- **Installable Agent Skill:** [skills/mailboxboy/SKILL.md](skills/mailboxboy/SKILL.md)
- **MCP Tool Reference:** [skills/mailboxboy/references/mcp-tools.md](skills/mailboxboy/references/mcp-tools.md)
- **Full Agent Operating Guide:** [docs/agent.md](docs/agent.md)

## Build & Verification Commands

```bash
make build       # Build ./bin/mailboxboy
make test        # Run go vet + go test -race -count=1 ./...
make fmt         # Format Go sources
```

## Non-Negotiable Repository & Runtime Rules

1. **Never commit secrets or personal data:** `.env`, `credentials.json`, `token.json`, `mailbox.db`, real email addresses, personal domains, host paths, or real email samples must never enter git. Tests and fixtures must strictly use synthetic RFC 2606 domains (`example.com`, `university.edu`, `*.example`).
2. **Never send or delete user email:** All mailbox reads must preserve unread flags (`BODY.PEEK[]`), and all agent-initiated classification runs must dry-run (`apply=false`) before mutating remote labels.
3. **Keep MCP stdio clean:** Any code invoked by `mailboxboy mcp` must write logs exclusively to `os.Stderr`; `os.Stdout` is reserved for JSON-RPC 2.0 frames.
4. **Update schemas & tests together:** Changes to the Decision / System One request/response payload must stay valid against `schemas/*.json` and pass `go test -race -count=1 ./...`.
