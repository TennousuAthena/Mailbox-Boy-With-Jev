package typesafe

import "encoding/json"

const (
	DefaultModel       = "jev-1.13.0"
	DefaultEndpoint    = "https://api.typesafe.ai/v1/systemone"
	StateSchemaVersion = "mailboxboy.state.v1"
	BodyTextMaxLength  = 12000
	SnippetMaxLength   = 512
)

const (
	QuestionSafetySpam  = "safety.spam"
	QuestionSafetyFraud = "safety.fraud"
)

type Request struct {
	Model     string              `json:"model"`
	State     State               `json:"state"`
	Questions map[string]Question `json:"questions"`
}

type State struct {
	SchemaVersion string                  `json:"schema_version"`
	Email         EmailState              `json:"email"`
	Owner         OwnerState              `json:"owner"`
	Taxonomy      map[string]TaxonomyTerm `json:"taxonomy"`
}

type EmailState struct {
	FromName        string   `json:"from_name"`
	FromAddress     string   `json:"from_address"`
	To              []string `json:"to"`
	Subject         string   `json:"subject"`
	Date            string   `json:"date"`
	BodyText        string   `json:"body_text"`
	ListUnsubscribe bool     `json:"list_unsubscribe"`
	HasAttachments  bool     `json:"has_attachments"`
	Snippet         string   `json:"snippet"`
}

type OwnerState struct {
	Addresses     []string `json:"addresses"`
	Note          string   `json:"note"`
	KnownSenders  []string `json:"known_senders"`
	CampusDomains []string `json:"campus_domains"`
}

type TaxonomyTerm struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type NoulCriteria struct {
	True  string `json:"true"`
	False string `json:"false"`
}

type Question struct {
	Type         string          `json:"type"`
	Instructions string          `json:"instructions"`
	Criteria     json.RawMessage `json:"criteria"`
}

func NoulQuestion(instructions, trueMeans, falseMeans string) (Question, error) {
	raw, err := json.Marshal(NoulCriteria{True: trueMeans, False: falseMeans})
	if err != nil {
		return Question{}, err
	}
	return Question{Type: "noul", Instructions: instructions, Criteria: raw}, nil
}

func ScoreQuestion(instructions string, levels []string) (Question, error) {
	raw, err := json.Marshal(levels)
	if err != nil {
		return Question{}, err
	}
	return Question{Type: "score", Instructions: instructions, Criteria: raw}, nil
}

func LabelQuestionID(id string) string {
	return "label." + id
}

func ScaleQuestionID(id string) string {
	return "scale." + id
}

type Response struct {
	Model   string            `json:"model"`
	Answers map[string]Answer `json:"answers"`
	Usage   Usage             `json:"usage"`
}

type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

type Answer struct {
	Type          string             `json:"type"`
	Noul          *float64           `json:"noul,omitempty"`
	Score         *float64           `json:"score,omitempty"`
	Legend        map[string]string  `json:"legend,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	Confidence    *float64           `json:"confidence,omitempty"`
}

func (a Answer) NoulValue() float64 {
	if a.Noul == nil {
		return 0
	}
	return *a.Noul
}

func (a Answer) ScoreValue() float64 {
	if a.Score == nil {
		return 0
	}
	return *a.Score
}

func (a Answer) ConfidenceValue() float64 {
	if a.Confidence == nil {
		return 0
	}
	return *a.Confidence
}
