package typesafe_test

import (
	"encoding/json"
	"testing"

	"mailbox-labeler/internal/typesafe"
	"mailbox-labeler/schemas"
)

func TestExampleRequestsMatchSchema(t *testing.T) {
	entries, err := schemas.FS.ReadDir("examples")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		raw, err := schemas.FS.ReadFile("examples/" + name)
		if err != nil {
			t.Fatal(err)
		}
		var req typesafe.Request
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatalf("%s unmarshal: %v", name, err)
		}
		if err := typesafe.ValidateRequest(req); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestClientRejectsInvalidRequest(t *testing.T) {
	req := typesafe.Request{
		Model:     typesafe.DefaultModel,
		State:     typesafe.State{SchemaVersion: "nope"},
		Questions: map[string]typesafe.Question{},
	}
	if err := typesafe.ValidateRequest(req); err == nil {
		t.Fatal("expected schema error")
	}
}
