package main

import (
	"fmt"
	"strings"

	"mailbox-labeler/internal/app"
	"mailbox-labeler/internal/config"
)

func cmdSafety(args []string) error {
	if len(args) != 2 && len(args) != 3 {
		return fmt.Errorf("usage: mailbox-labeler safety spam|fraud [dump] on|off")
	}
	kind := strings.ToLower(args[0])
	isDump := false
	valArg := args[1]
	if len(args) == 3 {
		if strings.ToLower(args[1]) != "dump" {
			return fmt.Errorf("usage: mailbox-labeler safety spam|fraud [dump] on|off")
		}
		isDump = true
		valArg = args[2]
	}
	on, err := parseOnOff(valArg)
	if err != nil {
		return err
	}
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return err
	}
	if isDump {
		if err := doc.SetSafetyDump(kind, on); err != nil {
			return err
		}
	} else {
		if err := doc.SetSafetyEnabled(kind, on); err != nil {
			return err
		}
	}
	if err := app.SaveTaxonomy(doc); err != nil {
		return err
	}
	state := "off"
	if on {
		state = "on"
	}
	if isDump {
		fmt.Printf("%s dump %s (taxonomy %s)\n", kind, state, config.TaxonomyPath())
		return nil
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
