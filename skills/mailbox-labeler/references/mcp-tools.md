# Mailbox-Labeler MCP Tools Reference

Start the built-in stdio Model Context Protocol (MCP) server with:

```bash
mailbox-labeler mcp
```

Optional `--mode imap|standalone` sets the default backend for the session. All JSON-RPC frames travel over `stdin`/`stdout`; diagnostic logs go exclusively to `stderr`.

## MCP Client Configuration

### Claude Desktop / Cursor / Generic MCP Host

```json
{
  "mcpServers": {
    "mailbox-labeler": {
      "command": "/absolute/path/to/mailbox-labeler",
      "args": ["mcp"],
      "env": {
        "MAILBOX_LABELER_CONFIG_DIR": "/path/to/config",
        "MAILBOX_LABELER_DATA_DIR": "/path/to/data"
      }
    }
  }
}
```

> Tip: If `.env` lives in `MAILBOX_LABELER_CONFIG_DIR` (default `~/.config/mailbox-labeler/.env`), Mailbox-Labeler loads it automatically — you do not need to duplicate credentials inside the MCP client JSON.

### Claude Code / Codex / OpenCode

Register the same stdio command (`command: "mailbox-labeler"`, `args: ["mcp"]`) in your agent's MCP configuration file.

---

## Tool Catalog

### 1. `mailbox_status` (Read-Only)
Inspects resolved mode, backend connectivity & capabilities, decision endpoint/model, taxonomy pack version, and SQLite statistics. Never returns passwords or API keys.

```json
{
  "mode": "imap",
  "check_backend": true
}
```

### 2. `mailbox_labels_list` (Read-Only)
Returns full `taxonomy.yaml` safety rules, owner hints, `pack_version`, `effective_pack_version`, and all label definitions.

```json
{}
```

### 3. `mailbox_labels_manage` (Mutating)
Manages `taxonomy.yaml` categories/labels, owner hints, safety rules, and remote labels/folders via `action`. Starter categories are optional and fully customizable:

| `action` | Key Parameters | Effect |
| --- | --- | --- |
| `init` | `force` (bool), `empty` (bool) | Create `taxonomy.yaml` with optional starter categories, or `empty: true` for a blank slate (safety rules + owner only) |
| `ensure` | `mode` (optional) | Create missing labels/folders on the remote mailbox for all enabled categories |
| `add` | `name`, `description`, optional `id`/`gmail`/`type`/`threshold`/`standalone`/`score_confidence`/`levels` | Add a custom category/label (`gmail` defaults to `name`; `standalone: true` evaluates independently in compact mode) |
| `set` | `id`, optional `name`/`description`/`gmail`/`threshold`/`enabled`/`standalone`/`score_confidence`/`levels` | Update an existing category/label |
| `enable` | `id` | Re-enable a disabled category/label |
| `disable` | `id` | Disable a category/label without deleting its definition |
| `remove` | `id` | Delete a category/label from `taxonomy.yaml` |
| `replace` | `labels` (array of label objects) | Atomically replace the entire category list with the user's chosen categories |
| `owner` | optional `note`/`addresses`/`known_senders`/`campus_domains` | Update owner hints and auto-spam veto lists |
| `safety` | `kind` (`spam`\|`fraud`), `enabled` (bool), `dump_to_gmail_spam` (bool) | Toggle safety rule or spam-dump behavior |

Example (replace starter categories with a custom set):
```json
{
  "action": "replace",
  "labels": [
    {"id": "finance", "name": "Finance", "description": "Banks, bills, invoices, receipts, and refunds."},
    {"id": "work", "name": "Work", "description": "Colleagues, projects, and workplace tools."},
    {"id": "action", "name": "Action Required", "description": "Requires an explicit reply or follow-up.", "standalone": true}
  ]
}
```

Example (enable safe tag-only backfill mode):
```json
{
  "action": "safety",
  "kind": "fraud",
  "dump_to_gmail_spam": false
}
```

### 4. `mailbox_sync` (Dry-Run by Default)
Runs incremental, `--full`, or `--since` classification. Resumes automatically by skipping messages already classified under the current `effective_pack_version`.
Before each `apply: true` call, complete a successful dry run with the same sync scope in the same MCP session. A dry run previews the cursor and labels without saving classifications or advancing the stored cursor.

```json
{
  "since": "7d",
  "apply": false,
  "pack_mode": "compact"
}
```

Returns counts (`processed`, `skipped`, `applied`, `failed`), `label_counts`, updated `cursor`, and up to 50 item summaries.

### 5. `mailbox_classify` (Dry-Run by Default)
Classifies a single remote `id` or local `eml_path` and returns parsed `auth` signals, raw model `answers`, token `usage`, and policy `decision`.

```json
{
  "id": "<id from mailbox_sync>",
  "apply": false
}
```

### 6. `mailbox_review_list` (Read-Only)
Lists messages currently tagged for review (`待复核`) from SQLite with `spam_score`, `fraud_score`, `labels`, `snippet`, and policy `notes`.

```json
{
  "limit": 30
}
```

### 7. `mailbox_review_resolve` (Mutating)
Resolves a reviewed message as `accept` (keep in INBOX and strip `待复核`) or `spam` (move to Spam). A call without `apply: true` only previews the outcome. The local review entry is cleared only after the remote operation succeeds.
Use the ID from `mailbox_review_list`; legacy IMAP IDs without a mailbox scope cannot be applied.

```json
{
  "id": "<id from mailbox_review_list>",
  "resolution": "accept",
  "apply": true
}
```
