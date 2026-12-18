package classify

import (
	"fmt"
	"strings"

	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/mail"
	"mailbox-labeler/internal/taxonomy"
	"mailbox-labeler/internal/typesafe"
)

const (
	noulInstruction      = "Does this email belong to the user category named in `taxonomy.%s.name`? Use `taxonomy.%s.description` as the complete definition. Answer yes only if the email matches that definition."
	fraudAuthInstruction = "Does this email belong to the user category named in `taxonomy.fraud.name`? Use `taxonomy.fraud.description` as the complete definition. Weigh both the message content and `email.auth` delivery signals (`dkim_from_aligned`, `dkim_pass_domains`, `spf`, `dmarc`, `reply_to_mismatch`, `sending_service`, `forwarded_via`, `link_domains`, `has_aligned_link`). Legitimate transactional or email-verification notices whose sender domain passes aligned DKIM (`dkim_from_aligned: true`) or arrives via reputable ESPs or personal forwarding are normally not impersonation fraud; failed/unaligned auth, mismatched reply-to or link domains, or credential/code theft indicate fraud."
)

func BuildRequest(doc taxonomy.Document, email mail.Email) (typesafe.Request, error) {
	return BuildRequestWithMode(doc, email, config.PackMode())
}

func BuildRequestWithMode(doc taxonomy.Document, email mail.Email, packMode string) (typesafe.Request, error) {
	if packMode == config.PackModeCompact {
		return buildCompactRequest(doc, email)
	}
	return buildFullRequest(doc, email)
}

// EffectivePackVersion scopes doc.PackVersion() by packMode so switching between
// compact (choice) and full (per-label noul) cleanly re-classifies cached rows.
func EffectivePackVersion(doc taxonomy.Document) string {
	base := doc.PackVersion()
	if config.PackMode() == config.PackModeCompact {
		return base + ":compact"
	}
	return base
}

func buildFullRequest(doc taxonomy.Document, email mail.Email) (typesafe.Request, error) {
	state := typesafe.State{
		SchemaVersion: typesafe.StateSchemaVersion,
		Email:         email.ToStateEmail(),
		Owner: typesafe.OwnerState{
			Addresses:     copyStrings(doc.Owner.Addresses),
			Note:          strings.TrimSpace(doc.Owner.Note),
			KnownSenders:  copyStrings(doc.Owner.KnownSenders),
			CampusDomains: copyStrings(doc.Owner.CampusDomains),
		},
		Taxonomy: map[string]typesafe.TaxonomyTerm{},
	}
	questions := map[string]typesafe.Question{}

	if doc.Safety.Spam.Enabled {
		term, q, err := safetyQuestion("spam", doc.Safety.Spam, false)
		if err != nil {
			return typesafe.Request{}, err
		}
		state.Taxonomy["spam"] = term
		questions[typesafe.QuestionSafetySpam] = q
	}
	if doc.Safety.Fraud.Enabled {
		term, q, err := safetyQuestion("fraud", doc.Safety.Fraud, email.Auth != nil)
		if err != nil {
			return typesafe.Request{}, err
		}
		state.Taxonomy["fraud"] = term
		questions[typesafe.QuestionSafetyFraud] = q
	}

	for _, label := range doc.Labels {
		if !label.Enabled {
			continue
		}
		state.Taxonomy[label.ID] = typesafe.TaxonomyTerm{
			Name:        strings.TrimSpace(label.Name),
			Description: strings.TrimSpace(label.Description),
		}
		q, err := userQuestion(label)
		if err != nil {
			return typesafe.Request{}, err
		}
		questions[label.QuestionID()] = q
	}

	if len(questions) == 0 {
		return typesafe.Request{}, fmt.Errorf("no enabled questions to send to decision model")
	}

	req := typesafe.Request{
		Model:     typesafe.DefaultModel,
		State:     state,
		Questions: questions,
	}
	if err := typesafe.ValidateRequest(req); err != nil {
		return typesafe.Request{}, err
	}
	return req, nil
}

// buildCompactRequest collapses mutually-exclusive life categories into a single
// `choice.category` question and inlines descriptions directly into each question
// (omitting redundant state.taxonomy). On bidirectional Instant models that cannot
// share KV cache across questions, this reduces forward passes from 13 to ~5 (~4x faster).
func buildCompactRequest(doc taxonomy.Document, email mail.Email) (typesafe.Request, error) {
	emailState := email.ToStateEmail()
	if emailState.BodyText != "" {
		// Snippet duplicates the start of body_text (~512 chars); drop it in
		// compact mode so Instant models don't re-read it across every question.
		emailState.Snippet = ""
	}
	state := typesafe.State{
		SchemaVersion: typesafe.StateSchemaVersion,
		Email:         emailState,
		Owner: typesafe.OwnerState{
			Addresses:     copyStrings(doc.Owner.Addresses),
			Note:          strings.TrimSpace(doc.Owner.Note),
			KnownSenders:  copyStrings(doc.Owner.KnownSenders),
			CampusDomains: copyStrings(doc.Owner.CampusDomains),
		},
	}
	questions := map[string]typesafe.Question{}

	if doc.Safety.Spam.Enabled {
		desc := strings.TrimSpace(doc.Safety.Spam.Description)
		instr := fmt.Sprintf("Is this email spam (%s)? Definition: %s Answer yes only if it matches this definition.",
			strings.TrimSpace(doc.Safety.Spam.Name), desc)
		q, err := typesafe.NoulQuestion(
			instr,
			orDefault(doc.Safety.Spam.TrueMeans, "The email matches this spam definition."),
			orDefault(doc.Safety.Spam.FalseMeans, "The email does not match this spam definition."),
		)
		if err != nil {
			return typesafe.Request{}, err
		}
		questions[typesafe.QuestionSafetySpam] = q
	}

	if doc.Safety.Fraud.Enabled {
		desc := strings.TrimSpace(doc.Safety.Fraud.Description)
		var instr string
		if email.Auth != nil {
			instr = fmt.Sprintf(
				"Is this email fraudulent (%s)? Definition: %s Weigh both the message content and `email.auth` delivery signals (`dkim_from_aligned`, `dkim_pass_domains`, `spf`, `dmarc`, `reply_to_mismatch`, `sending_service`, `forwarded_via`, `link_domains`, `has_aligned_link`). Legitimate login codes, email confirmations, bank notices, or messages whose sender domain passes aligned DKIM (`dkim_from_aligned: true`) or arrives via reputable ESPs or personal forwarding are normally NOT fraud; failed/unaligned auth, mismatched reply-to or link domains, or credential/OTP theft indicate fraud.",
				strings.TrimSpace(doc.Safety.Fraud.Name), desc,
			)
		} else {
			instr = fmt.Sprintf(
				"Is this email fraudulent (%s)? Definition: %s Legitimate login codes, email confirmations, and official notices are NOT fraud.",
				strings.TrimSpace(doc.Safety.Fraud.Name), desc,
			)
		}
		q, err := typesafe.NoulQuestion(
			instr,
			orDefault(doc.Safety.Fraud.TrueMeans, "The email matches this fraud definition."),
			orDefault(doc.Safety.Fraud.FalseMeans, "The email does not match this fraud definition."),
		)
		if err != nil {
			return typesafe.Request{}, err
		}
		questions[typesafe.QuestionSafetyFraud] = q
	}

	var catLabels []taxonomy.Label
	var standaloneLabels []taxonomy.Label
	for _, label := range doc.Labels {
		if !label.Enabled {
			continue
		}
		if label.Type == "score" || label.ID == "needs_reply" {
			standaloneLabels = append(standaloneLabels, label)
			continue
		}
		catLabels = append(catLabels, label)
	}

	if len(catLabels) >= 2 {
		opts := make(map[string]string, len(catLabels)+1)
		for _, l := range catLabels {
			opts[l.ID] = fmt.Sprintf("%s: %s", strings.TrimSpace(l.Name), strings.TrimSpace(l.Description))
		}
		opts["other"] = "Routine system/account notice or none of the above categories."
		q, err := typesafe.ChoiceQuestion(
			"Choose the primary category that best matches this email, or 'other' if none fits.",
			opts,
		)
		if err != nil {
			return typesafe.Request{}, err
		}
		questions[typesafe.QuestionChoiceCategory] = q
	} else {
		standaloneLabels = append(standaloneLabels, catLabels...)
	}

	for _, label := range standaloneLabels {
		if label.Type == "score" {
			levels := make([]string, 0, len(label.Levels))
			for _, lv := range label.Levels {
				levels = append(levels, strings.TrimSpace(lv.Description))
			}
			instr := fmt.Sprintf("Rate this email on %s (%s). If the email does not fit that scale, choose the lowest level.",
				strings.TrimSpace(label.Name), strings.TrimSpace(label.Description))
			q, err := typesafe.ScoreQuestion(instr, levels)
			if err != nil {
				return typesafe.Request{}, err
			}
			questions[label.QuestionID()] = q
			continue
		}
		instr := fmt.Sprintf("Does this email match %s? Definition: %s Answer yes only if it matches that definition.",
			strings.TrimSpace(label.Name), strings.TrimSpace(label.Description))
		q, err := typesafe.NoulQuestion(
			instr,
			orDefault(label.TrueMeans, "The email matches the definition."),
			orDefault(label.FalseMeans, "The email does not match the definition."),
		)
		if err != nil {
			return typesafe.Request{}, err
		}
		questions[label.QuestionID()] = q
	}

	if len(questions) == 0 {
		return typesafe.Request{}, fmt.Errorf("no enabled questions to send to decision model")
	}

	req := typesafe.Request{
		Model:     typesafe.DefaultModel,
		State:     state,
		Questions: questions,
	}
	if err := typesafe.ValidateRequest(req); err != nil {
		return typesafe.Request{}, err
	}
	return req, nil
}

func safetyQuestion(id string, rule taxonomy.SafetyRule, withAuth bool) (typesafe.TaxonomyTerm, typesafe.Question, error) {
	term := typesafe.TaxonomyTerm{
		Name:        strings.TrimSpace(rule.Name),
		Description: strings.TrimSpace(rule.Description),
	}
	instr := fmt.Sprintf(noulInstruction, id, id)
	if id == "fraud" && withAuth {
		instr = fraudAuthInstruction
	}
	q, err := typesafe.NoulQuestion(
		instr,
		orDefault(rule.TrueMeans, "The email matches the user's definition."),
		orDefault(rule.FalseMeans, "The email does not match the user's definition."),
	)
	return term, q, err
}

func userQuestion(label taxonomy.Label) (typesafe.Question, error) {
	if label.Type == "score" {
		levels := make([]string, 0, len(label.Levels))
		for _, lv := range label.Levels {
			levels = append(levels, strings.TrimSpace(lv.Description))
		}
		instr := fmt.Sprintf(
			"Rate this email using `taxonomy.%s.name` and `taxonomy.%s.description`. If the email does not fit that scale, choose the lowest level.",
			label.ID, label.ID,
		)
		return typesafe.ScoreQuestion(instr, levels)
	}
	return typesafe.NoulQuestion(
		fmt.Sprintf(noulInstruction, label.ID, label.ID),
		orDefault(label.TrueMeans, "The email matches the user's definition."),
		orDefault(label.FalseMeans, "The email does not match the user's definition."),
	)
}

func copyStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func orDefault(v, fallback string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return fallback
	}
	return v
}
