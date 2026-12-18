package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"mailboxboy/internal/app"
	"mailboxboy/internal/config"
	"mailboxboy/internal/gmailx"
	"mailboxboy/internal/imapx"
	"mailboxboy/internal/mailbox"
	"mailboxboy/internal/policy"
	"mailboxboy/internal/taxonomy"
)

func openBackend(ctx context.Context, explicitMode string) (mailbox.Client, error) {
	mode, err := config.ResolveMode(explicitMode)
	if err != nil {
		return nil, err
	}
	switch mode {
	case config.ModeStandalone:
		return gmailx.NewBackend(ctx)
	case config.ModeIMAP:
		return imapx.NewFromEnv(ctx)
	default:
		return nil, fmt.Errorf("unsupported mode %q", mode)
	}
}

func buildApplyRequest(dec policy.Decision, removeLabels []string) mailbox.ApplyRequest {
	add := make([]string, 0, len(dec.Labels))
	for _, name := range dec.Labels {
		name = strings.TrimSpace(name)
		if name != "" {
			add = append(add, name)
		}
	}
	rem := make([]string, 0, len(removeLabels))
	for _, name := range removeLabels {
		name = strings.TrimSpace(name)
		if name != "" {
			rem = append(rem, name)
		}
	}
	return mailbox.ApplyRequest{
		AddLabels:    add,
		RemoveLabels: rem,
		DumpToSpam:   dec.DumpToSpam,
		RemoveInbox:  dec.RemoveInbox,
	}
}

func applyDecisionWithClient(ctx context.Context, mb mailbox.Client, doc taxonomy.Document, messageID string, dec policy.Decision, removeLabels []string) error {
	req := buildApplyRequest(dec, removeLabels)
	if len(req.AddLabels) == 0 && len(req.RemoveLabels) == 0 && !req.DumpToSpam && !req.RemoveInbox {
		return nil
	}
	if len(req.AddLabels) > 0 {
		names := append([]string{}, req.AddLabels...)
		names = append(names, app.CollectGmailNames(doc)...)
		if err := mb.EnsureLabels(ctx, names); err != nil {
			return err
		}
	}
	if err := mb.Apply(ctx, messageID, req); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "applied labels to %s (%s)\n", messageID, mb.Mode())
	return nil
}
