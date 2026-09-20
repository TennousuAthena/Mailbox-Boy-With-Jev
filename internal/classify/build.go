package classify

import (
	"fmt"
	"strings"

	"mailboxboy/internal/mail"
	"mailboxboy/internal/taxonomy"
	"mailboxboy/internal/typesafe"
)

const noulInstruction = "Does this email belong to the user category named in `taxonomy.%s.name`? Use `taxonomy.%s.description` as the complete definition. Answer yes only if the email matches that definition."

func BuildRequest(doc taxonomy.Document, email mail.Email) (typesafe.Request, error) {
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
		term, q, err := safetyQuestion("spam", doc.Safety.Spam)
		if err != nil {
			return typesafe.Request{}, err
		}
		state.Taxonomy["spam"] = term
		questions[typesafe.QuestionSafetySpam] = q
	}
	if doc.Safety.Fraud.Enabled {
		term, q, err := safetyQuestion("fraud", doc.Safety.Fraud)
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
		return typesafe.Request{}, fmt.Errorf("no enabled questions to send to Jev")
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

func safetyQuestion(id string, rule taxonomy.SafetyRule) (typesafe.TaxonomyTerm, typesafe.Question, error) {
	term := typesafe.TaxonomyTerm{
		Name:        strings.TrimSpace(rule.Name),
		Description: strings.TrimSpace(rule.Description),
	}
	q, err := typesafe.NoulQuestion(
		fmt.Sprintf(noulInstruction, id, id),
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
