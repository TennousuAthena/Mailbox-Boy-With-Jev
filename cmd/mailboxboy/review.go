package main

import (
	"context"
	"fmt"
	"strconv"

	"mailboxboy/internal/app"
	"mailboxboy/internal/config"
	"mailboxboy/internal/policy"
	"mailboxboy/internal/store"
)

func cmdReview(ctx context.Context, explicitMode string, args []string) error {
	if m, rest, ok := flagVal(args, "--mode"); ok {
		if explicitMode == "" {
			explicitMode = m
		}
		args = rest
	}
	id, args, hasID := flagVal(args, "--id")
	args, accept := hasFlag(args, "--accept")
	args, spam := hasFlag(args, "--spam")
	args, apply := hasFlag(args, "--apply")
	args, asJSON := hasFlag(args, "--json")
	limitRaw, args, hasLimit := flagVal(args, "--limit")
	_ = args
	db, err := store.Open(config.DatabasePath())
	if err != nil {
		return err
	}
	defer db.Close()

	if !hasID {
		limit := 50
		if hasLimit {
			n, err := strconv.Atoi(limitRaw)
			if err != nil {
				return err
			}
			limit = n
		}
		rows, err := db.ListReview(limit)
		if err != nil {
			return err
		}
		if asJSON {
			return writeJSONStdout(formatReviewItems(rows))
		}
		if len(rows) == 0 {
			fmt.Println("no messages in review")
			return nil
		}
		for _, r := range rows {
			fmt.Printf("%s\t%s\t%s\t%v\n", r.MessageID, r.FromAddress, r.Subject, r.Labels)
		}
		return nil
	}

	rec, ok, err := db.Get(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("message %s is not in the local store", id)
	}
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	var removeLabels []string
	switch {
	case accept:
		rec.NeedsReview = false
		rec.Labels = withoutLabel(rec.Labels, config.ReviewLabel)
		removeLabels = append(removeLabels, config.ReviewLabel)
	case spam:
		rec.NeedsReview = false
		rec.DumpToSpam = true
		rec.Labels = withoutLabel(rec.Labels, config.ReviewLabel)
		removeLabels = append(removeLabels, config.ReviewLabel)
	default:
		return fmt.Errorf("usage: mailboxboy review --id ID --accept|--spam [--apply]")
	}
	if err := db.Upsert(rec); err != nil {
		return err
	}
	if apply {
		mb, err := openBackend(ctx, explicitMode)
		if err != nil {
			return err
		}
		defer mb.Close()
		dec := policy.Decision{
			DumpToSpam:  rec.DumpToSpam,
			RemoveInbox: rec.DumpToSpam,
			NeedsReview: rec.NeedsReview,
			Labels:      rec.Labels,
		}
		if rec.DumpToSpam {
			dec.Labels = append(dec.Labels, config.SecurityLabel)
		}
		if err := applyDecisionWithClient(ctx, mb, doc, rec.MessageID, dec, removeLabels); err != nil {
			return err
		}
	}
	if asJSON {
		return writeJSONStdout(map[string]any{
			"id":           rec.MessageID,
			"needs_review": rec.NeedsReview,
			"dump_to_spam": rec.DumpToSpam,
			"labels":       rec.Labels,
			"applied":      apply,
		})
	}
	fmt.Printf("updated local record %s review=%v spam=%v\n", rec.MessageID, rec.NeedsReview, rec.DumpToSpam)
	return nil
}

func withoutLabel(in []string, target string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == target {
			continue
		}
		out = append(out, s)
	}
	return out
}
