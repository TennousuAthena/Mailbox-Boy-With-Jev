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

func cmdReview(ctx context.Context, args []string) error {
	id, args, hasID := flagVal(args, "--id")
	args, accept := hasFlag(args, "--accept")
	args, spam := hasFlag(args, "--spam")
	args, apply := hasFlag(args, "--apply")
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
	switch {
	case accept:
		rec.NeedsReview = false
	case spam:
		rec.NeedsReview = false
		rec.DumpToSpam = true
	default:
		return fmt.Errorf("usage: mailboxboy review --id ID --accept|--spam [--apply]")
	}
	if err := db.Upsert(rec); err != nil {
		return err
	}
	fmt.Printf("updated local record %s review=%v spam=%v\n", rec.MessageID, rec.NeedsReview, rec.DumpToSpam)
	if apply {
		dec := policy.Decision{
			DumpToSpam:  rec.DumpToSpam,
			RemoveInbox: rec.DumpToSpam,
			NeedsReview: rec.NeedsReview,
			Labels:      rec.Labels,
		}
		if rec.DumpToSpam {
			dec.Labels = append(dec.Labels, config.SecurityLabel)
		}
		return applyDecision(ctx, doc, rec.MessageID, nil, dec)
	}
	return nil
}
