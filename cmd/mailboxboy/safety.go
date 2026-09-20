package main

import (
	"fmt"
	"strings"

	"mailboxboy/internal/app"
	"mailboxboy/internal/config"
)

func cmdSafety(args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: mailboxboy safety spam|fraud on|off")
	}
	kind := strings.ToLower(args[0])
	on, err := parseOnOff(args[1])
	if err != nil {
		return err
	}
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	if err := doc.SetSafetyEnabled(kind, on); err != nil {
		return err
	}
	if err := app.SaveTaxonomy(doc); err != nil {
		return err
	}
	state := "off"
	if on {
		state = "on"
	}
	fmt.Printf("%s %s (taxonomy %s)\n", kind, state, config.TaxonomyPath())
	return nil
}

func parseOnOff(v string) (bool, error) {
	switch strings.ToLower(v) {
	case "on", "true", "1", "enable", "enabled":
		return true, nil
	case "off", "false", "0", "disable", "disabled":
		return false, nil
	default:
		return false, fmt.Errorf("want on or off, got %q", v)
	}
}
