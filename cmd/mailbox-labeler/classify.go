package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"mailbox-labeler/internal/app"
	"mailbox-labeler/internal/classify"
	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/mail"
	"mailbox-labeler/internal/mailbox"
	"mailbox-labeler/internal/policy"
	"mailbox-labeler/internal/store"
	"mailbox-labeler/internal/taxonomy"
	"mailbox-labeler/internal/typesafe"
)

func cmdClassify(ctx context.Context, explicitMode string, args []string) error {
	if m, rest, ok := flagVal(args, "--mode"); ok {
		if explicitMode == "" {
			explicitMode = m
		}
		args = rest
	}
	emlPath, args, hasEML := flagVal(args, "--eml")
	id, args, hasID := flagVal(args, "--id")
	args, dump := hasFlag(args, "--dump-request")
	args, apply := hasFlag(args, "--apply")
	_, asJSON := hasFlag(args, "--json")
	_ = args
	if hasEML == hasID {
		return fmt.Errorf("usage: mailbox-labeler classify --eml FILE | --id MSG_ID")
	}
	if apply && !hasID {
		return fmt.Errorf("--apply requires --id")
	}
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	var (
		email     mail.Email
		messageID string
		threadID  string
		cursor    string
		mb        mailbox.Client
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
		mb, err = openBackend(ctx, explicitMode)
		if err != nil {
			return err
		}
		defer mb.Close()
		msg, err := mb.Fetch(ctx, id)
		if err != nil {
			return err
		}
		if msg.IsSpam {
			fmt.Printf("skip %s: already in SPAM\n", id)
			return nil
		}
		email = msg.Email
		messageID = msg.ID
		threadID = msg.ThreadID
		cursor = msg.Cursor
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
	if apply {
		if err := applyDecisionWithClient(ctx, mb, doc, messageID, dec, nil); err != nil {
			return err
		}
		if err := persistClassification(doc, messageID, threadID, cursor, email, resp, dec); err != nil {
			return err
		}
	}
	if asJSON {
		return writeJSONStdout(map[string]any{
			"id":           messageID,
			"from":         email.FromAddress,
			"subject":      email.Subject,
			"date":         email.Date,
			"body_mode":    email.BodyMode,
			"auth":         email.Auth,
			"pack_version": classify.EffectivePackVersion(doc),
			"model":        resp.Model,
			"usage":        resp.Usage,
			"answers":      resp.Answers,
			"decision":     dec,
			"applied":      apply,
		})
	}
	return nil
}

func printDecision(id string, email mail.Email, doc taxonomy.Document, resp *typesafe.Response, dec policy.Decision) {
	fmt.Fprintf(os.Stderr, "id=%s from=%s subject=%q pack=%s\n", id, email.FromAddress, email.Subject, classify.EffectivePackVersion(doc))
	if resp != nil {
		fmt.Fprintf(os.Stderr, "decision model=%s in=%d out=%d\n", resp.Model, resp.Usage.InputTokens, resp.Usage.OutputTokens)
		for k, a := range resp.Answers {
			switch a.Type {
			case "noul":
				fmt.Fprintf(os.Stderr, "  %s noul=%.3f\n", k, a.NoulValue())
			case "choice":
				fmt.Fprintf(os.Stderr, "  %s choice=%s p=%.3f confidence=%.3f\n", k, a.Choice, a.Probabilities[a.Choice], a.ConfidenceValue())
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
	return upsertClassification(db, doc, id, thread, hist, email, resp, dec)
}

func upsertClassification(db *store.DB, doc taxonomy.Document, id, thread, hist string, email mail.Email, resp *typesafe.Response, dec policy.Decision) error {
	return db.Upsert(store.Record{
		MessageID:    id,
		ThreadID:     thread,
		HistoryID:    hist,
		FromAddress:  email.FromAddress,
		Subject:      email.Subject,
		Date:         email.Date,
		Snippet:      email.Snippet,
		ClassifiedAt: time.Now(),
		PackVersion:  classify.EffectivePackVersion(doc),
		DumpToSpam:   dec.DumpToSpam,
		NeedsReview:  dec.NeedsReview,
		Labels:       dec.Labels,
		AnswersJSON:  store.MustJSON(resp),
		DecisionJSON: store.EncodeDecision(dec),
	})
}
