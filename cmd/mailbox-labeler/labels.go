package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"mailbox-labeler/internal/app"
	"mailbox-labeler/internal/classify"
	"mailbox-labeler/internal/mailbox"
	"mailbox-labeler/internal/taxonomy"
)

func cmdLabels(ctx context.Context, explicitMode string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: mailbox-labeler labels init|list|add|set|enable|disable|remove|ensure|strip")
	}
	switch args[0] {
	case "init":
		rest, force := hasFlag(args[1:], "--force")
		_, empty := hasFlag(rest, "--empty")
		path, err := app.InitTaxonomyWithOptions(force, empty)
		if err != nil {
			return err
		}
		fmt.Println("wrote", path)
		return nil
	case "list":
		_, asJSON := hasFlag(args[1:], "--json")
		doc, err := app.LoadTaxonomy()
		if err != nil {
			return err
		}
		if asJSON {
			return writeJSONStdout(map[string]any{
				"pack_version":           doc.PackVersion(),
				"effective_pack_version": classify.EffectivePackVersion(doc),
				"safety":                 doc.Safety,
				"owner":                  doc.Owner,
				"labels":                 doc.Labels,
			})
		}
		fmt.Printf("spam: enabled=%v dump=%v threshold=%.2f\n", doc.Safety.Spam.Enabled, doc.Safety.Spam.DumpToGmailSpam, doc.Safety.Spam.Threshold)
		fmt.Printf("fraud: enabled=%v dump=%v threshold=%.2f\n", doc.Safety.Fraud.Enabled, doc.Safety.Fraud.DumpToGmailSpam, doc.Safety.Fraud.Threshold)
		fmt.Printf("pack %s\n", doc.PackVersion())
		for _, l := range doc.Labels {
			extra := ""
			if l.IsStandalone() {
				extra = " standalone=true"
			}
			fmt.Printf("- %s type=%s enabled=%v%s name=%s gmail=%s\n", l.ID, l.Type, l.Enabled, extra, l.Name, l.Gmail)
		}
		return nil
	case "add":
		return labelsAdd(args[1:])
	case "set":
		return labelsSet(args[1:])
	case "enable":
		if len(args) != 2 {
			return fmt.Errorf("usage: mailbox-labeler labels enable ID")
		}
		return labelsSetEnabled(args[1], true)
	case "disable":
		if len(args) != 2 {
			return fmt.Errorf("usage: mailbox-labeler labels disable ID")
		}
		return labelsSetEnabled(args[1], false)
	case "remove":
		if len(args) != 2 {
			return fmt.Errorf("usage: mailbox-labeler labels remove ID")
		}
		return labelsRemove(args[1])
	case "ensure":
		return labelsEnsure(ctx, explicitMode, args[1:])
	case "strip":
		return labelsStrip(ctx, explicitMode, args[1:])
	default:
		return fmt.Errorf("unknown labels subcommand %q", args[0])
	}
}

func findLabelIndex(labels []taxonomy.Label, key string) int {
	for i := range labels {
		if labels[i].ID == key {
			return i
		}
	}
	for i := range labels {
		if labels[i].Name == key {
			return i
		}
	}
	return -1
}

func labelsAdd(args []string) error {
	id, args, _ := flagVal(args, "--id")
	name, args, _ := flagVal(args, "--name")
	desc, args, _ := flagVal(args, "--desc")
	gmail, args, _ := flagVal(args, "--gmail")
	typ, args, _ := flagVal(args, "--type")
	thRaw, args, hasTh := flagVal(args, "--threshold")
	_, standalone := hasFlag(args, "--standalone")
	if name == "" || desc == "" {
		return fmt.Errorf("usage: mailbox-labeler labels add --name NAME --desc TEXT [--id ID] [--gmail NAME] [--threshold N] [--standalone]")
	}
	if id == "" {
		var err error
		id, err = taxonomy.SlugID(name)
		if err != nil {
			return err
		}
	}
	if typ == "" {
		typ = "noul"
	}
	if gmail == "" && typ == "noul" {
		gmail = name
	}
	th := 0.65
	if hasTh {
		v, err := strconv.ParseFloat(thRaw, 64)
		if err != nil {
			return err
		}
		th = v
	}
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	if _, ok := doc.LabelByID(id); ok {
		return fmt.Errorf("label %s already exists", id)
	}
	doc.Labels = append(doc.Labels, taxonomy.Label{
		ID:          id,
		Enabled:     true,
		Standalone:  standalone,
		Type:        typ,
		Name:        name,
		Gmail:       gmail,
		Threshold:   th,
		Description: desc,
	})
	if err := app.SaveTaxonomy(doc); err != nil {
		return err
	}
	fmt.Println("added", id)
	return nil
}

func labelsSet(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: mailbox-labeler labels set ID [--name NAME] [--desc TEXT] [--gmail NAME] [--threshold N] [--enabled true|false] [--standalone true|false]")
	}
	id := args[0]
	args = args[1:]
	name, args, hasName := flagVal(args, "--name")
	desc, args, hasDesc := flagVal(args, "--desc")
	gmail, args, hasGmail := flagVal(args, "--gmail")
	thRaw, args, hasTh := flagVal(args, "--threshold")
	enRaw, args, hasEn := flagVal(args, "--enabled")
	stRaw, args, hasSt := flagVal(args, "--standalone")
	_ = args
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	idx := findLabelIndex(doc.Labels, id)
	if idx < 0 {
		return fmt.Errorf("label %s not found", id)
	}
	if hasName {
		doc.Labels[idx].Name = name
	}
	if hasDesc {
		doc.Labels[idx].Description = desc
	}
	if hasGmail {
		doc.Labels[idx].Gmail = gmail
	}
	if hasTh {
		v, err := strconv.ParseFloat(thRaw, 64)
		if err != nil {
			return err
		}
		doc.Labels[idx].Threshold = v
	}
	if hasEn {
		v, err := strconv.ParseBool(enRaw)
		if err != nil {
			return fmt.Errorf("invalid --enabled %q: %w", enRaw, err)
		}
		doc.Labels[idx].Enabled = v
	}
	if hasSt {
		v, err := strconv.ParseBool(stRaw)
		if err != nil {
			return fmt.Errorf("invalid --standalone %q: %w", stRaw, err)
		}
		doc.Labels[idx].Standalone = v
	}
	if err := app.SaveTaxonomy(doc); err != nil {
		return err
	}
	fmt.Println("updated", doc.Labels[idx].ID)
	return nil
}

func labelsSetEnabled(id string, enabled bool) error {
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	idx := findLabelIndex(doc.Labels, id)
	if idx < 0 {
		return fmt.Errorf("label %s not found", id)
	}
	doc.Labels[idx].Enabled = enabled
	if err := app.SaveTaxonomy(doc); err != nil {
		return err
	}
	if enabled {
		fmt.Println("enabled", doc.Labels[idx].ID)
	} else {
		fmt.Println("disabled", doc.Labels[idx].ID)
	}
	return nil
}

func labelsRemove(id string) error {
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	idx := findLabelIndex(doc.Labels, id)
	if idx < 0 {
		return fmt.Errorf("label %s not found", id)
	}
	removedID := doc.Labels[idx].ID
	doc.Labels = append(doc.Labels[:idx], doc.Labels[idx+1:]...)
	if err := app.SaveTaxonomy(doc); err != nil {
		return err
	}
	fmt.Println("removed", removedID)
	return nil
}

func labelsEnsure(ctx context.Context, explicitMode string, args []string) error {
	if m, _, ok := flagVal(args, "--mode"); ok && explicitMode == "" {
		explicitMode = m
	}
	mb, err := openBackend(ctx, explicitMode)
	if err != nil {
		return err
	}
	defer mb.Close()
	return labelsEnsureWithClient(ctx, mb)
}

func labelsEnsureWithClient(ctx context.Context, mb mailbox.Client) error {
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	names := app.CollectGmailNames(doc)
	if err := mb.EnsureLabels(ctx, names); err != nil {
		return err
	}
	fmt.Printf("ensured %d labels in %s mode (%s)\n", len(names), mb.Mode(), strings.Join(names, ", "))
	return nil
}

func labelsStrip(ctx context.Context, explicitMode string, args []string) error {
	if m, rest, ok := flagVal(args, "--mode"); ok {
		if explicitMode == "" {
			explicitMode = m
		}
		args = rest
	}
	among, args, hasIf := flagVal(args, "--if")
	if len(args) != 1 {
		return fmt.Errorf("usage: mailbox-labeler labels strip NAME [--if OTHER]")
	}
	name := args[0]
	mb, err := openBackend(ctx, explicitMode)
	if err != nil {
		return err
	}
	defer mb.Close()
	target := name
	if hasIf {
		target = among
	}
	n, err := mb.StripLabelWhere(ctx, name, target)
	if err != nil {
		return err
	}
	if hasIf {
		fmt.Printf("removed %s from %d messages labeled %s\n", name, n, among)
		return nil
	}
	fmt.Printf("removed %s from %d messages\n", name, n)
	return nil
}
