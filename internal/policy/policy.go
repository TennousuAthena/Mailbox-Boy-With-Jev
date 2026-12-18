package policy

import (
	"math"
	"sort"
	"strings"

	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/mail"
	"mailbox-labeler/internal/taxonomy"
	"mailbox-labeler/internal/typesafe"
)

type Decision struct {
	DumpToSpam  bool
	RemoveInbox bool
	NeedsReview bool
	ApplyLife   bool
	Labels      []string
	SafetyNoul  map[string]float64
	Notes       []string
}

func Decide(doc taxonomy.Document, email mail.Email, resp *typesafe.Response) Decision {
	d := Decision{
		ApplyLife:  true,
		SafetyNoul: map[string]float64{},
		Labels:     []string{},
	}
	if resp == nil {
		d.NeedsReview = true
		d.Labels = append(d.Labels, config.ReviewLabel)
		d.Notes = append(d.Notes, "missing typesafe response")
		return d
	}

	spamNoul := noulOf(resp, typesafe.QuestionSafetySpam)
	fraudNoul := noulOf(resp, typesafe.QuestionSafetyFraud)
	if doc.SpamEnabled() {
		d.SafetyNoul["spam"] = spamNoul
	}
	if doc.FraudEnabled() {
		d.SafetyNoul["fraud"] = fraudNoul
	}

	veto := knownSenderVeto(doc, email)
	spamHigh := doc.SpamEnabled() && spamNoul >= doc.Safety.Spam.Threshold
	fraudHigh := doc.FraudEnabled() && fraudNoul >= doc.Safety.Fraud.Threshold
	spamDump := spamHigh && doc.Safety.Spam.DumpToGmailSpam
	fraudDump := fraudHigh && doc.Safety.Fraud.DumpToGmailSpam

	if (spamHigh || fraudHigh) && veto {
		d.NeedsReview = true
		d.Labels = appendUnique(d.Labels, config.ReviewLabel)
		d.Notes = append(d.Notes, "known sender or campus domain vetoed auto-spam")
	} else if spamDump || fraudDump {
		d.DumpToSpam = true
		d.RemoveInbox = true
		d.ApplyLife = false
		d.Notes = append(d.Notes, "safety gate dump to Gmail SPAM")
		if fraudHigh {
			d.Labels = appendUnique(d.Labels, config.SecurityLabel)
		}
		return d
	} else if spamHigh || fraudHigh {
		d.NeedsReview = true
		d.Labels = appendUnique(d.Labels, config.ReviewLabel)
		if fraudHigh {
			d.Labels = appendUnique(d.Labels, config.SecurityLabel)
			d.Notes = append(d.Notes, "fraud above threshold (dump_to_gmail_spam=false)")
		} else {
			d.Notes = append(d.Notes, "spam above threshold (dump_to_gmail_spam=false)")
		}
	} else if safetyGray(doc, spamNoul, fraudNoul) {
		d.NeedsReview = true
		d.Labels = appendUnique(d.Labels, config.ReviewLabel)
		d.Notes = append(d.Notes, "safety gray zone")
	}

	if !d.ApplyLife {
		return d
	}

	appliedUser := false
	// Handle compact choice.category answer when present (single forward pass over life categories).
	if choiceAns, ok := resp.Answers[typesafe.QuestionChoiceCategory]; ok && choiceAns.Type == "choice" {
		appliedChoice := applyCategoryChoice(doc, choiceAns, &d)
		if appliedChoice {
			appliedUser = true
		}
	}

	for _, label := range doc.Labels {
		if !label.Enabled {
			continue
		}
		switch label.Type {
		case "score":
			names, ok := applyScore(resp, label)
			if ok {
				appliedUser = true
				d.Labels = appendUnique(d.Labels, names...)
			}
		default:
			ans, ok := resp.Answers[label.QuestionID()]
			if !ok || ans.Type != "noul" {
				continue
			}
			if ans.NoulValue() >= label.Threshold {
				appliedUser = true
				d.Labels = appendUnique(d.Labels, gmailName(label))
			}
		}
	}
	if hasEnabledUserLabels(doc) && !appliedUser {
		d.NeedsReview = true
		d.Labels = appendUnique(d.Labels, config.ReviewLabel)
		d.Notes = append(d.Notes, "no user label crossed its threshold")
	}
	return d
}

func hasEnabledUserLabels(doc taxonomy.Document) bool {
	for _, l := range doc.Labels {
		if l.Enabled {
			return true
		}
	}
	return false
}

func applyCategoryChoice(doc taxonomy.Document, ans typesafe.Answer, d *Decision) bool {
	type cand struct {
		label taxonomy.Label
		prob  float64
	}
	var cands []cand
	for _, l := range doc.Labels {
		if !l.Enabled || l.Type == "score" || l.IsStandalone() {
			continue
		}
		if p, ok := ans.Probabilities[l.ID]; ok {
			cands = append(cands, cand{label: l, prob: p})
		}
	}
	if len(cands) == 0 {
		return false
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].prob > cands[j].prob })

	// If "other" is clearly dominant (>= 0.55) and top real category is weak (< 0.40),
	// treat as a valid "no category" decision without forcing 待复核.
	otherProb := ans.Probabilities["other"]
	if otherProb >= 0.55 && cands[0].prob < 0.40 {
		return true
	}

	applied := false
	// Primary category triggers at >= 0.45 (or label threshold if lower);
	// secondary categories also attach at >= 0.30 to preserve multi-label semantics in one pass.
	for i, c := range cands {
		th := 0.45
		if c.label.Threshold > 0 && c.label.Threshold < th {
			th = c.label.Threshold
		}
		if i > 0 {
			th = 0.30
		}
		if c.prob >= th {
			d.Labels = appendUnique(d.Labels, gmailName(c.label))
			applied = true
		}
	}
	return applied
}

func applyScore(resp *typesafe.Response, label taxonomy.Label) ([]string, bool) {
	ans, ok := resp.Answers[label.QuestionID()]
	if !ok || ans.Type != "score" || len(label.Levels) == 0 {
		return nil, false
	}
	idx := int(math.Round(ans.ScoreValue()))
	if idx < 0 {
		idx = 0
	}
	if idx >= len(label.Levels) {
		idx = len(label.Levels) - 1
	}
	minConf := label.ScoreConfidence
	if minConf <= 0 {
		minConf = 0.7
	}
	if ans.ConfidenceValue() < minConf {
		idx = 0
	}
	name := strings.TrimSpace(label.Levels[idx].Gmail)
	if name == "" {
		return nil, true
	}
	return []string{name}, true
}

func gmailName(label taxonomy.Label) string {
	if strings.TrimSpace(label.Gmail) != "" {
		return label.Gmail
	}
	return label.Name
}

func noulOf(resp *typesafe.Response, id string) float64 {
	ans, ok := resp.Answers[id]
	if !ok {
		return 0
	}
	return ans.NoulValue()
}

func safetyGray(doc taxonomy.Document, spam, fraud float64) bool {
	if doc.SpamEnabled() {
		min := doc.Safety.Spam.GrayMin
		if min <= 0 {
			min = 0.55
		}
		if spam >= min && spam < doc.Safety.Spam.Threshold {
			return true
		}
	}
	if doc.FraudEnabled() {
		min := doc.Safety.Fraud.GrayMin
		if min <= 0 {
			min = 0.55
		}
		if fraud >= min && fraud < doc.Safety.Fraud.Threshold {
			return true
		}
	}
	return false
}

func knownSenderVeto(doc taxonomy.Document, email mail.Email) bool {
	from := strings.ToLower(strings.TrimSpace(email.FromAddress))
	for _, s := range doc.Owner.KnownSenders {
		if strings.ToLower(strings.TrimSpace(s)) == from {
			return true
		}
	}
	dom := mail.DomainOf(from)
	for _, d := range doc.Owner.CampusDomains {
		if strings.EqualFold(strings.TrimSpace(d), dom) {
			return true
		}
	}
	return false
}

func appendUnique(dst []string, in ...string) []string {
	seen := map[string]struct{}{}
	for _, s := range dst {
		seen[s] = struct{}{}
	}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		dst = append(dst, s)
	}
	return dst
}
