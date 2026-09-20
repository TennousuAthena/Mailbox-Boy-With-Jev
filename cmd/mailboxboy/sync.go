package main

import (
	"context"
	"fmt"
	"os"
	"strconv"

	"mailboxboy/internal/app"
	"mailboxboy/internal/classify"
	"mailboxboy/internal/config"
	"mailboxboy/internal/gmailx"
	"mailboxboy/internal/store"
	"mailboxboy/internal/taxonomy"
	"mailboxboy/internal/typesafe"
)

func cmdAuth(ctx context.Context, _ []string) error {
	if err := config.EnsureDirs(); err != nil {
		return err
	}
	oauthCfg, err := gmailx.LoadOAuthConfig(config.CredentialsPath())
	if err != nil {
		return fmt.Errorf("%w (place Desktop OAuth client JSON at %s)", err, config.CredentialsPath())
	}
	tok, err := gmailx.AuthFromWeb(ctx, oauthCfg)
	if err != nil {
		return err
	}
	if err := gmailx.SaveToken(config.TokenPath(), tok); err != nil {
		return err
	}
	fmt.Println("saved token to", config.TokenPath())
	return nil
}

func cmdSync(ctx context.Context, args []string) error {
	max := int64(50)
	if raw, rest, ok := flagVal(args, "--max"); ok {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return err
		}
		max = n
		args = rest
	}
	args, apply := hasFlag(args, "--apply")
	_, full := hasFlag(args, "--full")
	return syncAndClassify(ctx, max, apply, full, false, false)
}

func cmdRun(ctx context.Context, args []string) error {
	return cmdSync(ctx, args)
}

func syncAndClassify(ctx context.Context, max int64, apply, full, fromNow, quiet bool) error {
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	gc, err := gmailx.New(ctx)
	if err != nil {
		return err
	}
	db, err := store.Open(config.DatabasePath())
	if err != nil {
		return err
	}
	defer db.Close()

	ids, hist, err := nextMessageIDs(ctx, gc, db, max, full, fromNow)
	if err != nil {
		return err
	}
	client, err := typesafe.NewClient()
	if err != nil {
		return err
	}
	pack := doc.PackVersion()
	for _, id := range ids {
		if err := classifyGmailID(ctx, doc, pack, gc, db, client, id, apply); err != nil {
			return err
		}
	}
	if hist != 0 {
		if err := db.SetHistoryID(strconv.FormatUint(hist, 10)); err != nil {
			return err
		}
	}
	if !quiet || len(ids) > 0 {
		fmt.Printf("classified %d messages; history_id=%d apply=%v\n", len(ids), hist, apply)
	}
	return nil
}

func nextMessageIDs(ctx context.Context, gc *gmailx.Client, db *store.DB, max int64, full, fromNow bool) ([]string, uint64, error) {
	if full {
		return gc.ListRecentIDs(ctx, max)
	}
	saved, err := db.HistoryID()
	if err != nil {
		return nil, 0, err
	}
	if saved == "" {
		if fromNow {
			hist, err := gc.ProfileHistoryID(ctx)
			return nil, hist, err
		}
		return gc.ListRecentIDs(ctx, max)
	}
	start, err := strconv.ParseUint(saved, 10, 64)
	if err != nil {
		return gc.ListRecentIDs(ctx, max)
	}
	ids, hist, err := gc.HistoryAddedIDs(ctx, start)
	if gmailx.HistoryExpired(err) {
		fmt.Fprintln(os.Stderr, "gmail history expired; doing a recent full list")
		return gc.ListRecentIDs(ctx, max)
	}
	return ids, hist, err
}

func classifyGmailID(ctx context.Context, doc taxonomy.Document, pack string, gc *gmailx.Client, db *store.DB, client *typesafe.Client, id string, apply bool) error {
	existing, ok, err := db.Get(id)
	if err != nil {
		return err
	}
	if ok && existing.PackVersion == pack {
		return nil
	}
	msg, err := gc.Fetch(ctx, id)
	if err != nil {
		return err
	}
	if gmailx.HasSpam(msg.LabelIDs) {
		return nil
	}
	_, resp, dec, err := classify.Run(ctx, doc, msg.Email, client)
	if err != nil {
		return err
	}
	printDecision(id, msg.Email, doc, resp, dec)
	if apply {
		if err := applyDecision(ctx, doc, id, msg.LabelIDs, dec); err != nil {
			return err
		}
	}
	return persistClassification(doc, msg.ID, msg.ThreadID, strconv.FormatUint(msg.HistoryID, 10), msg.Email, resp, dec)
}
