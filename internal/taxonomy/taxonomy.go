package taxonomy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"

	"mailbox-labeler/internal/config"
)

var idPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

type Document struct {
	Safety Safety  `yaml:"safety" json:"safety"`
	Owner  Owner   `yaml:"owner" json:"owner"`
	Labels []Label `yaml:"labels" json:"labels"`
}

type Safety struct {
	Spam  SafetyRule `yaml:"spam" json:"spam"`
	Fraud SafetyRule `yaml:"fraud" json:"fraud"`
}

type SafetyRule struct {
	Enabled         bool    `yaml:"enabled" json:"enabled"`
	DumpToGmailSpam bool    `yaml:"dump_to_gmail_spam" json:"dump_to_gmail_spam"`
	Threshold       float64 `yaml:"threshold" json:"threshold"`
	GrayMin         float64 `yaml:"gray_min" json:"gray_min"`
	Name            string  `yaml:"name" json:"name"`
	Description     string  `yaml:"description" json:"description"`
	TrueMeans       string  `yaml:"true_means" json:"true_means"`
	FalseMeans      string  `yaml:"false_means" json:"false_means"`
}

type Owner struct {
	Addresses     []string `yaml:"addresses" json:"addresses"`
	Note          string   `yaml:"note" json:"note"`
	KnownSenders  []string `yaml:"known_senders" json:"known_senders"`
	CampusDomains []string `yaml:"campus_domains" json:"campus_domains"`
}

type Label struct {
	ID              string  `yaml:"id" json:"id"`
	Enabled         bool    `yaml:"enabled" json:"enabled"`
	Standalone      bool    `yaml:"standalone,omitempty" json:"standalone,omitempty"`
	Type            string  `yaml:"type" json:"type"`
	Name            string  `yaml:"name" json:"name"`
	Gmail           string  `yaml:"gmail" json:"gmail"`
	Threshold       float64 `yaml:"threshold" json:"threshold"`
	Description     string  `yaml:"description" json:"description"`
	TrueMeans       string  `yaml:"true_means" json:"true_means"`
	FalseMeans      string  `yaml:"false_means" json:"false_means"`
	ScoreConfidence float64 `yaml:"score_confidence" json:"score_confidence"`
	Levels          []Level `yaml:"levels" json:"levels"`
}

// IsStandalone reports whether a noul label should be evaluated as its own
// independent question in compact mode instead of folded into choice.category.
func (l Label) IsStandalone() bool {
	return l.Standalone || l.ID == "needs_reply"
}

type Level struct {
	Name        string `yaml:"name" json:"name"`
	Gmail       string `yaml:"gmail" json:"gmail"`
	Description string `yaml:"description" json:"description"`
}

func (d Document) SpamEnabled() bool  { return d.Safety.Spam.Enabled }
func (d Document) FraudEnabled() bool { return d.Safety.Fraud.Enabled }

func (l Label) QuestionID() string {
	if l.Type == "score" {
		return "scale." + l.ID
	}
	return "label." + l.ID
}

func LoadFile(path string) (Document, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Document{}, err
	}
	return Parse(raw)
}

func Parse(raw []byte) (Document, error) {
	var doc Document
	if err := unmarshalYAML(raw, &doc); err != nil {
		return Document{}, err
	}
	ApplyDefaults(&doc)
	if err := Validate(doc); err != nil {
		return Document{}, err
	}
	return doc, nil
}

func SaveFile(path string, doc Document) error {
	if err := Validate(doc); err != nil {
		return err
	}
	raw, err := marshalYAML(doc)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func Validate(doc Document) error {
	if err := validateSafety(doc.Safety.Spam, "spam"); err != nil {
		return err
	}
	if err := validateSafety(doc.Safety.Fraud, "fraud"); err != nil {
		return err
	}
	if strings.TrimSpace(doc.Owner.Note) == "" {
		return fmt.Errorf("owner.note is required")
	}
	enabled := 0
	seen := map[string]struct{}{}
	for i, l := range doc.Labels {
		if err := validateLabel(l, i); err != nil {
			return err
		}
		if _, ok := seen[l.ID]; ok {
			return fmt.Errorf("duplicate label id %q", l.ID)
		}
		seen[l.ID] = struct{}{}
		if l.Enabled {
			enabled++
		}
	}
	if enabled > config.MaxUserLabels {
		return fmt.Errorf("too many enabled labels (%d); max %d", enabled, config.MaxUserLabels)
	}
	if enabled == 0 && !doc.SpamEnabled() && !doc.FraudEnabled() {
		return fmt.Errorf("enable at least one safety check or user label")
	}
	return nil
}

func validateSafety(rule SafetyRule, id string) error {
	if strings.TrimSpace(rule.Name) == "" {
		return fmt.Errorf("safety.%s.name is required", id)
	}
	if strings.TrimSpace(rule.Description) == "" {
		return fmt.Errorf("safety.%s.description is required", id)
	}
	if rule.Threshold <= 0 {
		return fmt.Errorf("safety.%s.threshold must be > 0", id)
	}
	return nil
}

func validateLabel(l Label, i int) error {
	if !idPattern.MatchString(l.ID) {
		return fmt.Errorf("labels[%d].id %q must match %s", i, l.ID, idPattern)
	}
	if l.ID == "other" {
		return fmt.Errorf("labels[%d].id %q is reserved for compact-mode fallback", i, l.ID)
	}
	if strings.TrimSpace(l.Name) == "" {
		return fmt.Errorf("label %s: name is required", l.ID)
	}
	if strings.TrimSpace(l.Description) == "" {
		return fmt.Errorf("label %s: description is required", l.ID)
	}
	switch l.Type {
	case "noul":
		if l.Enabled && (l.Threshold <= 0 || l.Threshold > 1) {
			return fmt.Errorf("label %s: threshold must be in (0, 1]", l.ID)
		}
	case "score":
		if l.ScoreConfidence < 0 || l.ScoreConfidence > 1 {
			return fmt.Errorf("label %s: score_confidence must be in [0, 1]", l.ID)
		}
		if len(l.Levels) < 2 {
			return fmt.Errorf("label %s: score needs at least two levels", l.ID)
		}
		for j, lv := range l.Levels {
			if strings.TrimSpace(lv.Name) == "" || strings.TrimSpace(lv.Description) == "" {
				return fmt.Errorf("label %s level %d: name and description are required", l.ID, j)
			}
		}
	default:
		return fmt.Errorf("label %s: type must be noul or score", l.ID)
	}
	return nil
}

// ApplyDefaults fills missing default fields on a taxonomy document before
// validation or saving.
func ApplyDefaults(doc *Document) {
	setSafetyDefaults(&doc.Safety.Spam, "垃圾邮件")
	setSafetyDefaults(&doc.Safety.Fraud, "欺诈")
	if doc.Owner.Addresses == nil {
		doc.Owner.Addresses = []string{}
	}
	if doc.Owner.KnownSenders == nil {
		doc.Owner.KnownSenders = []string{}
	}
	if doc.Owner.CampusDomains == nil {
		doc.Owner.CampusDomains = []string{}
	}
	if strings.TrimSpace(doc.Owner.Note) == "" {
		doc.Owner.Note = "Owner reads Chinese and English. Classify by meaning, not language."
	}
	for i := range doc.Labels {
		l := &doc.Labels[i]
		if l.Type == "" {
			l.Type = "noul"
		}
		if l.Gmail == "" {
			l.Gmail = l.Name
		}
		if l.Type == "noul" && l.Threshold == 0 {
			l.Threshold = 0.65
		}
		if l.Type == "score" && l.ScoreConfidence == 0 {
			l.ScoreConfidence = 0.7
		}
		// Empty level gmail means classify only; do not write a Gmail label.
	}
}

func setSafetyDefaults(rule *SafetyRule, defaultName string) {
	if rule.Name == "" {
		rule.Name = defaultName
	}
	if rule.Threshold == 0 {
		rule.Threshold = 0.85
	}
	if rule.GrayMin == 0 {
		rule.GrayMin = 0.55
	}
	if rule.TrueMeans == "" {
		rule.TrueMeans = "The email matches this definition."
	}
	if rule.FalseMeans == "" {
		rule.FalseMeans = "The email does not match this definition."
	}
}

func (d Document) PackVersion() string {
	type view struct {
		Safety Safety  `json:"safety"`
		Labels []Label `json:"labels"`
		Owner  Owner   `json:"owner"`
	}
	raw, err := json.Marshal(view{Safety: d.Safety, Labels: d.Labels, Owner: d.Owner})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

func (d Document) LabelByID(id string) (Label, bool) {
	for _, l := range d.Labels {
		if l.ID == id {
			return l, true
		}
	}
	return Label{}, false
}

func (d *Document) SetSafetyEnabled(kind string, enabled bool) error {
	switch kind {
	case "spam":
		d.Safety.Spam.Enabled = enabled
	case "fraud":
		d.Safety.Fraud.Enabled = enabled
	default:
		return fmt.Errorf("unknown safety switch %q (spam or fraud)", kind)
	}
	return Validate(*d)
}

func (d *Document) SetSafetyDump(kind string, dump bool) error {
	switch kind {
	case "spam":
		d.Safety.Spam.DumpToGmailSpam = dump
	case "fraud":
		d.Safety.Fraud.DumpToGmailSpam = dump
	default:
		return fmt.Errorf("unknown safety switch %q (spam or fraud)", kind)
	}
	return Validate(*d)
}

func SlugID(name string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(name))
	s = strings.ReplaceAll(s, "-", "_")
	s = strings.ReplaceAll(s, " ", "_")
	if idPattern.MatchString(s) {
		return s, nil
	}
	return "", fmt.Errorf("cannot derive id from %q; pass --id matching %s", name, idPattern)
}
