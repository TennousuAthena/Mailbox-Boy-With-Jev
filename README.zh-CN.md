<div align="center">

# 📬 Mailbox-Labeler

**面向 AI Agent 的个人邮件分类与整理引擎**

*兼容任意 **Decision / System One**（`/v1/decisions`、`/v1/systemone`）接口 · 内置 **MCP Server** 与 **Agent Skill** · 免 OAuth **IMAP** + **Gmail API** 双模式*

[English](README.md) | **简体中文**

[![Go](https://img.shields.io/badge/Go-1.24+-00ADD8?logo=go&logoColor=white)](go.mod)
[![MCP](https://img.shields.io/badge/MCP-Stdio%20Server-6E56CF)](skills/mailbox-labeler/references/mcp-tools.md)
[![Agent Skill](https://img.shields.io/badge/Agent-Skill%20Ready-10B981)](skills/mailbox-labeler/SKILL.md)
[![Decision / System One](https://img.shields.io/badge/API-Decision%20%2F%20System%20One-F59E0B)](#核心特性)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

</div>

---

**Mailbox-Labeler** 从设计之初就面向 **AI Agent 调用**（通过内置 **MCP 服务** 或可安装的 **Agent Skill**），而不是让人手动折腾 YAML、OAuth 和命令行。它对接**任意兼容 Decision / System One 协议的决策接口**（`/v1/decisions` 或 `/v1/systemone`，自建或远端均可）对中英文混合邮件进行安全与生活类别打分，再由确定性的 Go 策略层执行阈值判断、反诈骗鉴权校验、待复核路由和邮箱标签写入。

- **兼容任意 Decision / System One 接口：** 适配任何实现结构化 Decision（`/v1/decisions`）或 System One（`/v1/systemone`）协议（`noul` / `choice` / `score`）的服务端，部署方式与底层推理框架完全由用户自行选择。
- **绝不发信、绝不删信、不改未读状态：** 无任何发信/删信接口；IMAP 拉取全程使用 `BODY.PEEK[]`，未读邮件保持未读。
- **不挑邮箱服务商、告别繁琐 OAuth：** 支持通用 **IMAP**（仅需应用专用密码 / 授权码，兼容 Gmail、QQ、163/126、iCloud、Fastmail、Proton Bridge 及自建邮局），同时保留 **Gmail API OAuth (`standalone`)** 模式。
- **原生 Agent 生态：** 内置零依赖 **MCP stdio 服务（`mailbox-labeler mcp`）**、结构化 **`--json` CLI**、可打包安装的 **[`skills/mailbox-labeler/SKILL.md`](skills/mailbox-labeler/SKILL.md)**，以及专门写给 Agent 的 **[操作手册（`docs/agent.md`）](docs/agent.md)**。

---

## ⚡ 一键交给 Agent 启动（复制即用 Prompt）

将下面这段提示词直接发给你的 AI Agent（Claude Code、Codex、Cursor、Antigravity、OpenCode 等），它会自动完成编译、决策接口配置、安全初始化、演练（dry-run）与 MCP 接入：

```text
请帮我部署并配置 Mailbox-Labeler（仓库：https://github.com/TennousuAthena/Mailbox-Labeler，或直接使用当前本地目录），严格按照仓库内的 docs/agent.md 和 skills/mailbox-labeler/SKILL.md 执行：

1. 编译二进制（`make build`）并运行 `make test` 确认测试全部通过。
2. 向我确认可用的 Decision / System One 接口地址（支持 `/v1/systemone` 或 `/v1/decisions`）、模型 ID 及是否需要 API Key，并验证接口连通性。
3. 询问我使用 IMAP 模式（推荐：仅需应用专用密码/授权码，支持 Gmail/QQ/163/iCloud/Fastmail）还是 standalone（Google OAuth），并引导我把凭据安全写入 `.env`——严禁在终端日志或聊天中打印、泄露或提交任何密码、Token 和密钥。
4. 初始化 `taxonomy.yaml`（可用 `labels init` 加载可选的预设分类模板，或用 `labels init --empty` 从空白开始），先和我一起确认或自定义分类标签（保留、改名、修改描述、增删或完全替换），并开启安全“仅打标”模式（`mailbox-labeler safety spam dump off` 与 `mailbox-labeler safety fraud dump off`），确保不会自动移入垃圾箱。
5. 运行 `./bin/mailbox-labeler status --json` 确认连通性，再对最近 20 封邮件执行演练（`./bin/mailbox-labeler sync --max 20 --json`，不加 `--apply`），把分类汇总表展示给我审核；经我确认后再执行 `--apply` 写标签或注册 `mailbox-labeler mcp`。
```

---

## 🤖 作为 Agent Skill 或 MCP Server 使用

### 方式一：安装为 Agent Skill

本仓库已按标准结构打包好 Skill：[`skills/mailbox-labeler/SKILL.md`](skills/mailbox-labeler/SKILL.md)（附 MCP 工具文档 [`skills/mailbox-labeler/references/mcp-tools.md`](skills/mailbox-labeler/references/mcp-tools.md)）：

```bash
# 通过 skills CLI 一键安装
npx skills add TennousuAthena/Mailbox-Labeler

# 或将 skills/mailbox-labeler 复制/软链到你的 Agent Skills 目录
```

### 方式二：接入内置 MCP 服务（`mailbox-labeler mcp`）

编译二进制（`make build`）后，在 Claude Desktop、Cursor、Claude Code、Codex 或任意 MCP 客户端中添加配置：

```json
{
  "mcpServers": {
    "mailbox-labeler": {
      "command": "/绝对路径/Mailbox-Labeler/bin/mailbox-labeler",
      "args": ["mcp"]
    }
  }
}
```

> 建议将 `.env` 放在 `~/.config/mailbox-labeler/.env`（或指定 `MAILBOX_LABELER_CONFIG_DIR`），无需把密码或 API Key 写进 MCP 配置文件。

#### 内置 MCP 工具一览

| 工具名 | 权限属性 | 说明 |
| --- | --- | --- |
| `mailbox_status` | 只读 | 检查模式、邮箱连通性、Decision / System One 接口与模型配置、标签版本哈希及 SQLite 统计（绝不返回密钥） |
| `mailbox_labels_list` | 只读 | 读取当前 `taxonomy.yaml` 安全开关、阈值、归属提示与所有标签定义 |
| `mailbox_labels_manage` | 写入 | 执行 `init`（可选预设或 `empty` 空白初始化）、`ensure`（远端建标签/目录）、`add`/`set`/`enable`/`disable`/`remove`/`replace` 自定义分类、`owner` 提示，或切换 `safety`（`enabled` / `dump_to_gmail_spam`） |
| `mailbox_sync` | 默认演练（`apply=false`） | 增量、`--since`（如 `7d`、`60d`、`YYYY-MM-DD`）或 `--full` 批量分类，显式传 `apply: true` 才写回邮箱 |
| `mailbox_classify` | 默认演练（`apply=false`） | 单封邮件（远端 `id` 或本地 `.eml`）精细诊断，返回鉴权特征、模型原始分值与策略结论 |
| `mailbox_review_list` | 只读 | 查看 `待复核` 队列（含 `spam_score`、`fraud_score`、标签与策略说明） |
| `mailbox_review_resolve` | 写入 | 将待复核邮件标记为 `accept`（保留并移除 `待复核`）或 `spam` |

完整的 Agent 调用规范、CLI `--json` 输出协议与调优策略见 **[`docs/agent.md`](docs/agent.md)** 和 **[`AGENTS.md`](AGENTS.md)**。

---

## ✨ 核心特性

| 模块 | 能力说明 |
| --- | --- |
| **双模式邮箱接入** | **`imap` 模式**（免 GCP/OAuth，仅需应用专用密码/授权码，自动识别 Gmail `X-GM-EXT-1` 多标签、自动发送 163/126 所需的 RFC 2971 `ID`、RFC 6154 `\Junk` 自动发现、支持 `copy`/`move` 策略与实时 `IDLE` 推送）与 **`standalone` 模式**（Google Gmail API OAuth + 可选 Pub/Sub）。 |
| **兼容任意 Decision / System One 接口** | 对接任意实现 **Decision（`/v1/decisions`）** 或 **System One（`/v1/systemone`）** 结构化决策协议（`noul` / `choice` / `score`）的服务端，不绑定特定推理框架或部署方式。默认 **`compact` 紧凑模式**用单道 `choice.category` 合并互斥生活类目，将单封请求从 13 题压缩到 5 题（约 **4× 提速**），同时支持切换 `full` 13 题模式。 |
| **反诈骗 `email.auth` 与 HTML DOM 渲染** | 完整解码 UTF-8、`Windows-1252`、`GBK/GB18030`、`Big5`；将 HTML 邮件按 DOM 渲染为干净文本（过滤 CSS、隐藏预览和 1×1 追踪像素）；自动提取 `SPF`/`DKIM`/`DMARC`、组织域名 DKIM 对齐、`Reply-To` 异常、发信服务商（SendGrid/SES/Salesforce 等）、转发链（Cloudflare Email Routing/SRS）与链接域名，显著消除银行/机构邮件的诈骗误杀。 |
| **三段式 IMAP 批处理流水线** | `FetchBatch(16)`（单次 `UID FETCH BODY.PEEK[]` 批量预取）→ 多并发分类 worker（默认 8）→ `ApplyBatch(8)`（Gmail 上按标签合并 `UID COPY` 批量写回）+ 即时 SQLite 断点落盘。 |
| **确定性 Go 安全闸门** | 阈值、白名单一票否决（`known_senders`/`campus_domains`）、`dump_to_gmail_spam: false` 仅打标保护以及 `待复核` 兜底全部由 Go 代码确定性执行。 |

---

## 🏗 系统架构

```mermaid
flowchart LR
  agent["AI Agent / MCP / Skill"] -->|stdio MCP 或 --json CLI| app["Mailbox-Labeler (Go)"]
  mb["IMAP / Gmail API"] -->|BODY.PEEK 批量预取| parse["编码修复 + HTML DOM + email.auth"]
  parse --> req["Compact 5Q / Full 13Q + Schema 校验"]
  req --> model["Decision / System One 接口 (/v1/decisions 或 /v1/systemone)"]
  model --> gate["Go 确定性安全策略闸门"]
  gate --> db[("SQLite 缓存与断点游标")]
  gate -->|ApplyBatch 批量写标签| mb
```

---

## 🚀 手动快速上手（CLI / Docker）

<details>
<summary>展开查看 CLI 与 Docker Compose 命令</summary>

### 环境要求
- Go 1.24+
- 任意支持 **Decision / System One**（`/v1/decisions` 或 `/v1/systemone`）协议的决策服务端（自建或远端均可）
- 任一支持 IMAP 的邮箱账号与应用专用密码/授权码（或 `standalone` 模式的 Google OAuth `credentials.json`）

### 编译与运行（IMAP 模式）
```bash
cp .env.example .env
# 在 .env 中填入 IMAP_HOST、IMAP_USER、IMAP_PASS、DECISION_ENDPOINT、DECISION_MODEL（以及可选的 DECISION_API_KEY）

make check
make build

./bin/mailbox-labeler labels init
./bin/mailbox-labeler safety spam dump off
./bin/mailbox-labeler safety fraud dump off
./bin/mailbox-labeler status --json
./bin/mailbox-labeler sync --max 20 --json            # 安全演练（不写邮箱）
./bin/mailbox-labeler labels ensure
./bin/mailbox-labeler sync --since 7d --apply --json  # 断点续跑历史回溯
./bin/mailbox-labeler serve                           # 常驻守护进程（:8080 + IMAP IDLE）
```

### Docker Compose 常驻部署
详见 [`docs/deploy.md`](docs/deploy.md)。

</details>

---

## 📁 项目结构

```text
Mailbox-Labeler/
├── AGENTS.md                         # Coding Agent 自动发现的仓库规则与入口
├── Makefile                          # build / test / test-race / vet / fmt / check
├── skills/
│   └── mailbox-labeler/
│       ├── SKILL.md                  # 可打包安装的 Agent Skill
│       └── references/mcp-tools.md   # MCP 配置示例与工具 Schema
├── cmd/mailbox-labeler/                   # CLI、serve 守护进程与内置 MCP 服务
├── internal/
│   ├── mailbox/                      # 与服务商无关的邮箱与批处理接口
│   ├── imapx/                        # IMAP 客户端、批处理、RFC 2971 ID、IDLE
│   ├── gmailx/                       # Standalone Gmail API OAuth 与 Pub/Sub 后端
│   ├── mail/                         # 多编码解码、HTML DOM 渲染、email.auth 特征提取
│   ├── classify/                     # Compact (5Q) 与 Full (13Q) 请求构建与执行
│   ├── policy/                       # Go 安全闸门与多标签决策策略
│   ├── typesafe/                     # Decision / System One 接口客户端与 Schema 校验
│   ├── taxonomy/                     # YAML 标签体系解析与 pack_version 哈希
│   ├── store/                        # SQLite 分类缓存与分模式隔离游标
│   └── config/                       # XDG 路径、模式解析、性能与解析参数
├── configs/                          # 内置默认 taxonomy YAML
├── schemas/                          # 冻结的决策请求/响应 JSON Schema
├── docs/
│   ├── agent.md                      # 专门面向 AI Agent 与 MCP 的操作手册
│   ├── design.md                     # 架构设计、流水线与安全策略
│   ├── usage.md                      # CLI 与环境变量完整参考
│   └── deploy.md                     # Docker Compose 部署指南
└── testdata/                         # 合成测试 .eml 与评估集
```

---

## 🔒 安全与隐私

- **支持本地自建推理：** 将 `DECISION_ENDPOINT` 指向本机自建的 Decision / System One 服务端时，邮件正文全程不出本机。
- **严禁泄露配置与凭据：** `.env`、`credentials.json`、`token.json`、`mailbox.db` 均已加入 `.gitignore` 与 `.dockerignore`。
- **默认无破坏性操作：** 无发信/删信功能，读取使用 `BODY.PEEK[]` 保留未读状态，MCP 与 CLI 默认先演练（`apply=false`）。

## 📄 许可协议

本项目采用 [MIT 开源协议](LICENSE)。
