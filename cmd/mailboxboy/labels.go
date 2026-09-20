package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"mailboxboy/internal/app"
	"mailboxboy/internal/gmailx"
	"mailboxboy/internal/taxonomy"
)

func cmdLabels(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: mailboxboy labels init|list|add|set|disable|ensure|strip")
	}
	switch args[0] {
	case "init":
		_, force := hasFlag(args[1:], "--force")
		path, err := app.InitTaxonomy(force)
		if err != nil {
			return err
		}
		fmt.Println("wrote", path)
		return nil
	case "list":
		doc, err := app.LoadTaxonomy()
		if err != nil {
			return err
		}
		fmt.Printf("spam: enabled=%v dump=%v threshold=%.2f\n", doc.Safety.Spam.Enabled, doc.Safety.Spam.DumpToGmailSpam, doc.Safety.Spam.Threshold)
		fmt.Printf("fraud: enabled=%v dump=%v threshold=%.2f\n", doc.Safety.Fraud.Enabled, doc.Safety.Fraud.DumpToGmailSpam, doc.Safety.Fraud.Threshold)
		fmt.Printf("pack %s\n", doc.PackVersion())
		for _, l := range doc.Labels {
			fmt.Printf("- %s type=%s enabled=%v name=%s gmail=%s\n", l.ID, l.Type, l.Enabled, l.Name, l.Gmail)
		}
		return nil
	case "add":
		return labelsAdd(args[1:])
	case "set":
		return labelsSet(args[1:])
	case "disable":
		if len(args) != 2 {
			return fmt.Errorf("usage: mailboxboy labels disable ID")
		}
		return labelsDisable(args[1])
	case "ensure":
		return labelsEnsure(ctx)
	case "strip":
		return labelsStrip(ctx, args[1:])
	default:
		return fmt.Errorf("unknown labels subcommand %q", args[0])
	}
}

func labelsAdd(args []string) error {
	id, args, _ := flagVal(args, "--id")
	name, args, _ := flagVal(args, "--name")
	desc, args, _ := flagVal(args, "--desc")
	gmail, args, _ := flagVal(args, "--gmail")
	typ, args, _ := flagVal(args, "--type")
	thRaw, args, _ := flagVal(args, "--threshold")
	_ = args
	if name == "" || desc == "" {
		return fmt.Errorf("usage: mailboxboy labels add --name NAME --desc TEXT [--id ID]")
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
	th := 0.65
	if thRaw != "" {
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
		return fmt.Errorf("usage: mailboxboy labels set ID [--name NAME] [--desc TEXT] [--gmail NAME] [--threshold N]")
	}
	id := args[0]
	args = args[1:]
	name, args, hasName := flagVal(args, "--name")
	desc, args, hasDesc := flagVal(args, "--desc")
	gmail, args, hasGmail := flagVal(args, "--gmail")
	thRaw, args, hasTh := flagVal(args, "--threshold")
	_ = args
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	found := false
	for i := range doc.Labels {
		if doc.Labels[i].ID != id && doc.Labels[i].Name != id {
			continue
		}
		found = true
		if hasName {
			doc.Labels[i].Name = name
		}
		if hasDesc {
			doc.Labels[i].Description = desc
		}
		if hasGmail {
			doc.Labels[i].Gmail = gmail
		}
		if hasTh {
			v, err := strconv.ParseFloat(thRaw, 64)
			if err != nil {
				return err
			}
			doc.Labels[i].Threshold = v
		}
	}
	if !found {
		return fmt.Errorf("label %s not found", id)
	}
	if err := app.SaveTaxonomy(doc); err != nil {
		return err
	}
	fmt.Println("updated", id)
	return nil
}

func labelsDisable(id string) error {
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	found := false
	for i := range doc.Labels {
		if doc.Labels[i].ID == id || doc.Labels[i].Name == id {
			doc.Labels[i].Enabled = false
			found = true
		}
	}
	if !found {
		return fmt.Errorf("label %s not found", id)
	}
	if err := app.SaveTaxonomy(doc); err != nil {
		return err
	}
	fmt.Println("disabled", id)
	return nil
}

func labelsEnsure(ctx context.Context) error {
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	gc, err := gmailx.New(ctx)
	if err != nil {
		return err
	}
	names := app.CollectGmailNames(doc)
	ids, err := gc.EnsureLabels(ctx, names)
	if err != nil {
		return err
	}
	fmt.Printf("ensured %d gmail labels (%s)\n", len(names), strings.Join(names, ", "))
	_ = ids
	return nil
}

func labelsStrip(ctx context.Context, args []string) error {
	among, args, hasIf := flagVal(args, "--if")
	if len(args) != 1 {
		return fmt.Errorf("usage: mailboxboy labels strip NAME [--if OTHER]")
	}
	name := args[0]
	gc, err := gmailx.New(ctx)
	if err != nil {
		return err
	}
	var n int
	if hasIf {
		n, err = gc.StripLabelWhere(ctx, name, among)
	} else {
		n, err = gc.StripLabel(ctx, name)
	}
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
