package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"mailboxboy/internal/app"
	"mailboxboy/internal/classify"
	"mailboxboy/internal/config"
	"mailboxboy/internal/gmailx"
	"mailboxboy/internal/mail"
	"mailboxboy/internal/policy"
	"mailboxboy/internal/store"
	"mailboxboy/internal/taxonomy"
	"mailboxboy/internal/typesafe"
)

func cmdClassify(ctx context.Context, args []string) error {
	emlPath, args, hasEML := flagVal(args, "--eml")
	id, args, hasID := flagVal(args, "--id")
	args, dump := hasFlag(args, "--dump-request")
	args, apply := hasFlag(args, "--apply")
	_ = args
	if hasEML == hasID {
		return fmt.Errorf("usage: mailboxboy classify --eml FILE | --id GMAIL_ID")
	}
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	var (
		email     mail.Email
		messageID string
		threadID  string
		historyID string
		labelIDs  []string
	)
	if hasEML {
		raw, err := os.ReadFile(emlPath)
		if err != nil {
			return err
		}
		email, err = mail.ParseEML(raw)
		if err != nil {
			return err
		}
		messageID = emlPath
	} else {
		gc, err := gmailx.New(ctx)
		if err != nil {
			return err
		}
		msg, err := gc.Fetch(ctx, id)
		if err != nil {
			return err
		}
		if gmailx.HasSpam(msg.LabelIDs) {
			fmt.Printf("skip %s: already in Gmail SPAM\n", id)
			return nil
		}
		email = msg.Email
		messageID = msg.ID
		threadID = msg.ThreadID
		historyID = strconv.FormatUint(msg.HistoryID, 10)
		labelIDs = msg.LabelIDs
	}
	req, err := classify.BuildRequest(doc, email)
	if err != nil {
		return err
	}
	if dump {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(req); err != nil {
			return err
		}
		return nil
	}
	client, err := typesafe.NewClient()
	if err != nil {
		return err
	}
	_, resp, dec, err := classify.Run(ctx, doc, email, client)
	if err != nil {
		return err
	}
	printDecision(messageID, email, doc, resp, dec)
	if err := persistClassification(doc, messageID, threadID, historyID, email, resp, dec); err != nil {
		return err
	}
	if apply {
		if !hasID {
			return fmt.Errorf("--apply requires --id (Gmail)")
		}
		return applyDecision(ctx, doc, messageID, labelIDs, dec)
	}
	return nil
}

func printDecision(id string, email mail.Email, doc taxonomy.Document, resp *typesafe.Response, dec policy.Decision) {
	fmt.Fprintf(os.Stderr, "id=%s from=%s subject=%q pack=%s\n", id, email.FromAddress, email.Subject, doc.PackVersion())
	if resp != nil {
		fmt.Fprintf(os.Stderr, "jev model=%s in=%d out=%d\n", resp.Model, resp.Usage.InputTokens, resp.Usage.OutputTokens)
		for k, a := range resp.Answers {
			switch a.Type {
			case "noul":
				fmt.Fprintf(os.Stderr, "  %s noul=%.3f\n", k, a.NoulValue())
			case "score":
				fmt.Fprintf(os.Stderr, "  %s score=%.3f confidence=%.3f\n", k, a.ScoreValue(), a.ConfidenceValue())
			}
		}
	}
	fmt.Fprintf(os.Stderr, "dump_spam=%v review=%v labels=%s notes=%s\n",
		dec.DumpToSpam, dec.NeedsReview, strings.Join(dec.Labels, ","), strings.Join(dec.Notes, "; "))
}

func persistClassification(doc taxonomy.Document, id, thread, hist string, email mail.Email, resp *typesafe.Response, dec policy.Decision) error {
	db, err := store.Open(config.DatabasePath())
	if err != nil {
		return err
	}
	defer db.Close()
	return db.Upsert(store.Record{
		MessageID:    id,
		ThreadID:     thread,
		HistoryID:    hist,
		FromAddress:  email.FromAddress,
		Subject:      email.Subject,
		Date:         email.Date,
		Snippet:      email.Snippet,
		ClassifiedAt: time.Now(),
		PackVersion:  doc.PackVersion(),
		DumpToSpam:   dec.DumpToSpam,
		NeedsReview:  dec.NeedsReview,
		Labels:       dec.Labels,
		AnswersJSON:  store.MustJSON(resp),
		DecisionJSON: store.EncodeDecision(dec),
	})
}

func applyDecision(ctx context.Context, doc taxonomy.Document, messageID string, current []string, dec policy.Decision) error {
	add := make([]string, 0, len(dec.Labels)+1)
	for _, name := range dec.Labels {
		name = strings.TrimSpace(name)
		if name != "" {
			add = append(add, name)
		}
	}
	var remove []string
	if dec.RemoveInbox {
		remove = append(remove, "INBOX")
	}
	if dec.DumpToSpam {
		add = append(add, "SPAM")
	}
	if len(add) == 0 && len(remove) == 0 {
		return nil
	}
	gc, err := gmailx.New(ctx)
	if err != nil {
		return err
	}
	names := append([]string{}, add...)
	names = append(names, app.CollectGmailNames(doc)...)
	idMap, err := gc.EnsureLabels(ctx, names)
	if err != nil {
		return err
	}
	if dec.DumpToSpam {
		idMap["SPAM"] = "SPAM"
	}
	if err := gc.Apply(ctx, messageID, add, remove, idMap); err != nil {
		return err
	}
	_ = current
	fmt.Fprintf(os.Stderr, "applied labels to %s\n", messageID)
	return nil
}
