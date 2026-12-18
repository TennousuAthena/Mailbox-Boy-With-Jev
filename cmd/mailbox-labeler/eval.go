package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"mailbox-labeler/internal/app"
	"mailbox-labeler/internal/classify"
	"mailbox-labeler/internal/eval"
	"mailbox-labeler/internal/mail"
	"mailbox-labeler/internal/typesafe"
)

func cmdEval(ctx context.Context, args []string) error {
	golden, args, _ := flagVal(args, "--golden")
	emlDir, args, _ := flagVal(args, "--eml-dir")
	_ = args
	if golden == "" {
		golden = "testdata/golden.jsonl"
	}
	if emlDir == "" {
		emlDir = "testdata/eml"
	}
	cases, err := eval.LoadGolden(golden)
	if err != nil {
		return err
	}
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	client, err := typesafe.NewClient()
	if err != nil {
		return err
	}
	var report eval.Report
	for _, c := range cases {
		path := c.EML
		if path != "" && !filepath.IsAbs(path) {
			path = filepath.Join(emlDir, filepath.Base(path))
			if _, err := os.Stat(path); err != nil {
				path = c.EML
				if !filepath.IsAbs(path) {
					path = filepath.Join(emlDir, c.EML)
				}
			}
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("%s: %w", c.ID, err)
		}
		email, err := mail.ParseEML(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", c.ID, err)
		}
		_, _, dec, err := classify.Run(ctx, doc, email, client)
		if err != nil {
			return fmt.Errorf("%s: %w", c.ID, err)
		}
		report.Add(c.Language, c.ExpectedLabels, dec.Labels, c.ExpectSpamDump, dec.DumpToSpam)
	}
	fmt.Print(report.String())
	return nil
}
