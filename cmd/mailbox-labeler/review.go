package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"mailbox-labeler/internal/app"
	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/imapx"
	"mailbox-labeler/internal/policy"
	"mailbox-labeler/internal/store"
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

	var resolution string
	switch {
	case accept:
		resolution = "accept"
	case spam:
		resolution = "spam"
	default:
		return fmt.Errorf("usage: mailbox-labeler review --id ID --accept|--spam [--apply]")
	}
	rec, err := resolveReview(ctx, db, explicitMode, id, resolution, apply)
	if err != nil {
		return err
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
	fmt.Printf("review resolution for %s review=%v spam=%v applied=%v\n", rec.MessageID, rec.NeedsReview, rec.DumpToSpam, apply)
	return nil
}

func resolveReview(ctx context.Context, db *store.DB, mode, id, resolution string, apply bool) (store.Record, error) {
	rec, ok, err := db.Get(id)
	if err != nil {
		return store.Record{}, err
	}
	if !ok {
		return store.Record{}, fmt.Errorf("message %s is not in the local store", id)
	}
	rec.NeedsReview = false
	rec.Labels = withoutLabel(rec.Labels, config.ReviewLabel)
	if resolution == "spam" {
		rec.DumpToSpam = true
	}
	if !apply {
		return rec, nil
	}

	doc, err := app.LoadTaxonomy()
	if err != nil {
		return store.Record{}, err
	}
	mb, err := openBackend(ctx, mode)
	if err != nil {
		return store.Record{}, err
	}
	defer mb.Close()
	if imapClient, ok := mb.(*imapx.Client); ok {
		if err := imapClient.ValidateMessageID(rec.MessageID); err != nil {
			return store.Record{}, err
		}
	} else {
		if strings.HasPrefix(rec.MessageID, "imap:") || rec.ThreadID == "" {
			return store.Record{}, fmt.Errorf("review record does not belong to the configured Gmail mailbox")
		}
		msg, err := mb.Fetch(ctx, rec.MessageID)
		if err != nil {
			return store.Record{}, err
		}
		if msg.ID != rec.MessageID || msg.ThreadID != rec.ThreadID {
			return store.Record{}, fmt.Errorf("review record does not belong to the configured Gmail mailbox")
		}
	}
	dec := policy.Decision{
		DumpToSpam:  rec.DumpToSpam,
		RemoveInbox: rec.DumpToSpam,
		Labels:      rec.Labels,
	}
	if rec.DumpToSpam {
		dec.Labels = append(dec.Labels, config.SecurityLabel)
	}
	if err := applyDecisionWithClient(ctx, mb, doc, rec.MessageID, dec, []string{config.ReviewLabel}); err != nil {
		return store.Record{}, err
	}
	return rec, db.Upsert(rec)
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
