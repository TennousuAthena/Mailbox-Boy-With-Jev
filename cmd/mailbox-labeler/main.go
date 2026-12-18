package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"mailbox-labeler/internal/config"
)

func main() {
	config.LoadDotEnv()
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "mailbox-labeler: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	config.LoadDotEnv()
	mode, args, _ := flagVal(args, "--mode")
	if bm, rest, ok := flagVal(args, "--body-mode"); ok {
		switch strings.ToLower(strings.TrimSpace(bm)) {
		case config.BodyModeRendered, config.BodyModeText, config.BodyModeRawHTML:
			_ = os.Setenv("MAILBOX_LABELER_BODY_MODE", strings.ToLower(strings.TrimSpace(bm)))
		default:
			return fmt.Errorf("invalid --body-mode %q (want rendered, text, or raw_html)", bm)
		}
		args = rest
	}
	if rest, ok := hasFlag(args, "--no-auth"); ok {
		_ = os.Setenv("MAILBOX_LABELER_INCLUDE_AUTH", "false")
		args = rest
	}
	if pm, rest, ok := flagVal(args, "--pack-mode"); ok {
		switch strings.ToLower(strings.TrimSpace(pm)) {
		case config.PackModeCompact, config.PackModeFull:
			_ = os.Setenv("MAILBOX_LABELER_PACK_MODE", strings.ToLower(strings.TrimSpace(pm)))
		default:
			return fmt.Errorf("invalid --pack-mode %q (want compact or full)", pm)
		}
		args = rest
	}
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(os.Stdout, usage())
		return nil
	}
	cmd, rest := args[0], args[1:]
	ctx := context.Background()
	switch cmd {
	case "auth":
		return cmdAuth(ctx, mode, rest)
	case "status":
		return cmdStatus(ctx, mode, rest)
	case "safety":
		return cmdSafety(rest)
	case "labels":
		return cmdLabels(ctx, mode, rest)
	case "classify":
		return cmdClassify(ctx, mode, rest)
	case "sync":
		return cmdSync(ctx, mode, rest)
	case "run":
		return cmdRun(ctx, mode, rest)
	case "review":
		return cmdReview(ctx, mode, rest)
	case "eval":
		return cmdEval(ctx, rest)
	case "serve":
		return cmdServe(ctx, mode, rest)
	case "mcp":
		return cmdMCP(ctx, mode, rest)
	default:
		return fmt.Errorf("unknown command %q\n%s", cmd, usage())
	}
}

func usage() string {
	return strings.TrimSpace(`
Mailbox-Labeler — personal mail classifier for any Decision / System One compatible endpoint.

Modes:
  standalone  Google Gmail API with Desktop OAuth (credentials.json + token.json)
  imap        Generic IMAP with username + password / App Password / 授权码
              (auto-selected when IMAP_HOST or IMAP_USER is set, or pass --mode)

Usage:
  mailbox-labeler [--mode standalone|imap] auth
  mailbox-labeler [--mode standalone|imap] status [--offline] [--json]
  mailbox-labeler safety spam|fraud [dump] on|off
  mailbox-labeler labels init [--empty] [--force]
  mailbox-labeler labels list [--json]
  mailbox-labeler labels add --name NAME --desc TEXT [--id ID] [--gmail NAME] [--type noul|score] [--threshold N] [--standalone]
  mailbox-labeler labels set ID [--name NAME] [--desc TEXT] [--gmail NAME] [--threshold N] [--enabled true|false] [--standalone true|false]
  mailbox-labeler labels enable ID
  mailbox-labeler labels disable ID
  mailbox-labeler labels remove ID
  mailbox-labeler [--mode standalone|imap] labels ensure
  mailbox-labeler [--mode standalone|imap] labels strip NAME [--if OTHER]
  mailbox-labeler [--mode standalone|imap] classify --eml FILE [--dump-request] [--json]
  mailbox-labeler [--mode standalone|imap] classify --id MSG_ID [--dump-request] [--apply] [--json]
  mailbox-labeler [--mode standalone|imap] sync [--max N] [--since YYYY-MM-DD|Nd] [--concurrency N] [--pack-mode compact|full] [--apply] [--full] [--json]
  mailbox-labeler [--mode standalone|imap] run [--max N] [--since YYYY-MM-DD|Nd] [--concurrency N] [--pack-mode compact|full] [--apply] [--full] [--json]
  mailbox-labeler review [--limit N] [--json]
  mailbox-labeler [--mode standalone|imap] review --id MSG_ID --accept|--spam [--apply] [--json]
  mailbox-labeler eval [--golden FILE] [--eml-dir DIR]
  mailbox-labeler [--mode standalone|imap] serve [--listen ADDR] [--poll DURATION] [--apply|--no-apply] [--max N] [--topic TOPIC] [--idle|--no-idle]
  mailbox-labeler [--mode standalone|imap] mcp          # stdio Model Context Protocol server for AI agents

Decision / System One API (supports /v1/systemone and /v1/decisions; legacy STARTLUX_* / TYPESAFE_* aliases also work):
  DECISION_ENDPOINT         decision endpoint URL (default http://127.0.0.1:8000/v1/systemone)
  DECISION_API_KEY          optional Bearer token (required if your endpoint enforces auth)
  DECISION_MODEL            model ID to send (required on multi-model endpoints)
  DECISION_THINK_MODE       optional auto | never | always (omit to use server default)
  DECISION_GATE             optional confidence gate in [0, 1]
  DECISION_THINK_BUDGET     optional max thought tokens
  DECISION_MIX              optional readout mix in [0, 1]
  DECISION_TIMEOUT          HTTP timeout (default 180s)

Environment (legacy MAILBOXBOY_* aliases also work):
  MAILBOX_LABELER_MODE           standalone | imap | auto (default auto)
  MAILBOX_LABELER_PACK_MODE      compact (default, 5Q choice ~4x faster) | full (13Q per-label noul)
  MAILBOX_LABELER_CONCURRENCY    parallel classification workers in sync (default 8)
  MAILBOX_LABELER_BODY_MODE      rendered (default, HTML DOM text) | text (plain-first) | raw_html
  MAILBOX_LABELER_BODY_MAX_CHARS max email body chars sent to model (default 3000, max 12000)
  MAILBOX_LABELER_INCLUDE_AUTH   true (default) | false — include SPF/DKIM/DMARC/ESP/link signals
  MAILBOX_LABELER_CONFIG_DIR     taxonomy, Gmail credentials and token
  MAILBOX_LABELER_DATA_DIR       SQLite database
  MAILBOX_LABELER_LISTEN         serve bind address (default :8080)
  MAILBOX_LABELER_POLL           sync poll interval (default 5s; 0 disables poll)
  MAILBOX_LABELER_WEBHOOK_TOKEN  optional shared secret for /hooks/*

Standalone (Google OAuth) environment:
  GMAIL_PUBSUB_TOPIC        optional projects/ID/topics/NAME for Gmail users.watch

IMAP environment:
  IMAP_HOST                 IMAP server host[:port] (e.g. imap.gmail.com:993, imap.qq.com:993)
  IMAP_USER                 IMAP login username / email
  IMAP_PASS                 IMAP password / App Password / 授权码
  IMAP_TLS                  tls (default, 993) | starttls (143) | insecure
  IMAP_INBOX                mailbox to watch (default INBOX)
  IMAP_SPAM_MAILBOX         optional spam folder override (auto-detected via \Junk)
  IMAP_LABEL_MODE           auto (default) | copy | move
  IMAP_LABEL_PREFIX         optional folder prefix for labels (e.g. Labels/)
  IMAP_IDLE                 true (default) | false — real-time IDLE watcher in serve
`) + "\n"
}

func flagVal(args []string, name string) (string, []string, bool) {
	out := make([]string, 0, len(args))
	var val string
	found := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == name && i+1 < len(args):
			val = args[i+1]
			found = true
			i++
		case strings.HasPrefix(a, name+"="):
			val = strings.TrimPrefix(a, name+"=")
			found = true
		default:
			out = append(out, a)
		}
	}
	return val, out, found
}

func hasFlag(args []string, name string) ([]string, bool) {
	out := make([]string, 0, len(args))
	found := false
	for _, a := range args {
		if a == name {
			found = true
			continue
		}
		out = append(out, a)
	}
	return out, found
}
