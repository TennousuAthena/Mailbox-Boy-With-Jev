package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"mailboxboy/internal/config"
)

func main() {
	config.LoadDotEnv()
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "mailboxboy: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	config.LoadDotEnv()
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(os.Stdout, usage())
		return nil
	}
	cmd, rest := args[0], args[1:]
	ctx := context.Background()
	switch cmd {
	case "auth":
		return cmdAuth(ctx, rest)
	case "safety":
		return cmdSafety(rest)
	case "labels":
		return cmdLabels(ctx, rest)
	case "classify":
		return cmdClassify(ctx, rest)
	case "sync":
		return cmdSync(ctx, rest)
	case "run":
		return cmdRun(ctx, rest)
	case "review":
		return cmdReview(ctx, rest)
	case "eval":
		return cmdEval(ctx, rest)
	case "serve":
		return cmdServe(ctx, rest)
	default:
		return fmt.Errorf("unknown command %q\n%s", cmd, usage())
	}
}

func usage() string {
	return strings.TrimSpace(`
MailboxBoy — personal mail classifier using TypeSafe Jev.

Usage:
  mailboxboy auth
  mailboxboy safety spam|fraud on|off
  mailboxboy labels init [--force]
  mailboxboy labels list
  mailboxboy labels add --id ID --name NAME --desc TEXT [--gmail NAME] [--type noul|score]
  mailboxboy labels set ID [--name NAME] [--desc TEXT] [--gmail NAME] [--threshold N]
  mailboxboy labels disable ID
  mailboxboy labels ensure
  mailboxboy labels strip NAME [--if OTHER]
  mailboxboy classify --eml FILE [--dump-request] [--apply]
  mailboxboy classify --id GMAIL_ID [--dump-request] [--apply]
  mailboxboy sync [--max N] [--apply] [--full]
  mailboxboy run [--max N] [--apply] [--full]
  mailboxboy review [--limit N]
  mailboxboy review --id GMAIL_ID --accept|--spam [--apply]
  mailboxboy eval [--golden FILE] [--eml-dir DIR]
  mailboxboy serve [--listen ADDR] [--poll DURATION] [--apply|--no-apply] [--max N] [--topic TOPIC]

Environment:
  TYPESAFE_API_KEY          required to call Jev (or put it in .env)
  MAILBOXBOY_CONFIG_DIR     taxonomy, Gmail credentials and token
  MAILBOXBOY_DATA_DIR       SQLite database
  MAILBOXBOY_LISTEN         serve bind address (default :8080)
  MAILBOXBOY_POLL           history poll interval (default 5s; 0 disables poll)
  MAILBOXBOY_WEBHOOK_TOKEN  optional shared secret for /hooks/*
  GMAIL_PUBSUB_TOPIC        optional projects/ID/topics/NAME for Gmail users.watch
  .env                      loaded from the project folder or ~/.config/mailboxboy/

Serve:
  New INBOX mail is classified immediately via Gmail history. POST /hooks/gmail
  accepts a Gmail Pub/Sub push (or POST /hooks/sync) so you do not wait for the
  next poll. Gmail itself cannot call a random URL; point a Pub/Sub push
  subscription at https://your-host/hooks/gmail?token=... and set
  GMAIL_PUBSUB_TOPIC if you want users.watch. Polling still labels mail if
  Pub/Sub is not set up. GET /healthz is the Docker health check.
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
