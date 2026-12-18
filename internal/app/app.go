package app

import (
	"fmt"
	"os"

	"mailbox-labeler/configs"
	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/taxonomy"
)

func LoadTaxonomy() (taxonomy.Document, error) {
	path := config.TaxonomyPath()
	doc, err := taxonomy.LoadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return taxonomy.Document{}, fmt.Errorf("no taxonomy at %s; run mailbox-labeler labels init", path)
		}
		return taxonomy.Document{}, err
	}
	return doc, nil
}

func SaveTaxonomy(doc taxonomy.Document) error {
	if err := config.EnsureDirs(); err != nil {
		return err
	}
	return taxonomy.SaveFile(config.TaxonomyPath(), doc)
}

func InitTaxonomy(force bool) (string, error) {
	if err := config.EnsureDirs(); err != nil {
		return "", err
	}
	path := config.TaxonomyPath()
	if _, err := os.Stat(path); err == nil && !force {
		return path, fmt.Errorf("taxonomy already exists at %s (use --force to overwrite)", path)
	}
	doc, err := taxonomy.Parse(configs.DefaultTaxonomy)
	if err != nil {
		return "", err
	}
	if err := taxonomy.SaveFile(path, doc); err != nil {
		return "", err
	}
	return path, nil
}

func CollectGmailNames(doc taxonomy.Document) []string {
	names := []string{config.ReviewLabel, config.SecurityLabel}
	for _, l := range doc.Labels {
		if !l.Enabled {
			continue
		}
		if l.Type == "score" {
			for _, lv := range l.Levels {
				if lv.Gmail != "" {
					names = append(names, lv.Gmail)
				}
			}
			continue
		}
		if l.Gmail != "" {
			names = append(names, l.Gmail)
		}
	}
	return names
}
