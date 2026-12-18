package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"mailbox-labeler/internal/app"
	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/gmailx"
	"mailbox-labeler/internal/imapx"
	"mailbox-labeler/internal/mailbox"
	"mailbox-labeler/internal/policy"
	"mailbox-labeler/internal/store"
	"mailbox-labeler/internal/taxonomy"
)

type storeCopyRefAdapter struct {
	db *store.DB
}

func (a *storeCopyRefAdapter) GetCopyRef(scope string, key imapx.CopyRefKey, folder string) (imapx.CopyRef, bool, error) {
	ref, ok, err := a.db.GetCopyRef(scope, key.SrcValidity, key.SrcUID, folder)
	return imapx.CopyRef{UIDValidity: ref.DstValidity, UID: ref.DstUID}, ok, err
}

func (a *storeCopyRefAdapter) ListFolderCopyRefs(scope, folder string) (map[imapx.CopyRefKey]imapx.CopyRef, error) {
	rows, err := a.db.ListFolderCopyRefs(scope, folder)
	if err != nil {
		return nil, err
	}
	out := make(map[imapx.CopyRefKey]imapx.CopyRef, len(rows))
	for k, v := range rows {
		out[imapx.CopyRefKey{SrcValidity: k.SrcValidity, SrcUID: k.SrcUID}] = imapx.CopyRef{
			UIDValidity: v.DstValidity,
			UID:         v.DstUID,
		}
	}
	return out, nil
}

func (a *storeCopyRefAdapter) PutCopyRef(scope string, key imapx.CopyRefKey, folder string, dst imapx.CopyRef) error {
	return a.db.PutCopyRef(scope, key.SrcValidity, key.SrcUID, folder, store.CopyRef{
		DstValidity: dst.UIDValidity,
		DstUID:      dst.UID,
	})
}

func (a *storeCopyRefAdapter) DeleteCopyRef(scope string, key imapx.CopyRefKey, folder string) error {
	return a.db.DeleteCopyRef(scope, key.SrcValidity, key.SrcUID, folder)
}

func (a *storeCopyRefAdapter) DeleteFolderCopyRefsByDest(scope, folder string, dstValidity uint32, dstUIDs []uint32) error {
	return a.db.DeleteFolderCopyRefsByDest(scope, folder, dstValidity, dstUIDs)
}

func openBackend(ctx context.Context, explicitMode string) (mailbox.Client, error) {
	mode, err := config.ResolveMode(explicitMode)
	if err != nil {
		return nil, err
	}
	switch mode {
	case config.ModeStandalone:
		return gmailx.NewBackend(ctx)
	case config.ModeIMAP:
		c, err := imapx.NewFromEnv(ctx)
		if err != nil {
			return nil, err
		}
		db, err := store.Open(config.DatabasePath())
		if err != nil {
			_ = c.Close()
			return nil, err
		}
		c.SetCopyRefStore(&storeCopyRefAdapter{db: db}, db.Close)
		return c, nil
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
