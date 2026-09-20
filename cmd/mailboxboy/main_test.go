package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mailboxboy/internal/typesafe"
)

func TestCLIDumpRequestAndSafetySwitch(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("MAILBOXBOY_CONFIG_DIR", tmp)
	t.Setenv("MAILBOXBOY_DATA_DIR", tmp)

	if err := run([]string{"labels", "init"}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"safety", "spam", "off"}); err != nil {
		t.Fatal(err)
	}

	eml := filepath.Join("..", "..", "testdata", "eml", "tuition_en.eml")
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	err = run([]string{"classify", "--eml", eml, "--dump-request"})
	_ = w.Close()
	os.Stdout = old
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1<<20)
	n, readErr := r.Read(buf)
	if readErr != nil && n == 0 {
		t.Fatal(readErr)
	}
	payload := buf[:n]
	var req typesafe.Request
	if err := json.Unmarshal(payload, &req); err != nil {
		t.Fatalf("dump json: %v\n%s", err, payload)
	}
	if err := typesafe.ValidateRequest(req); err != nil {
		t.Fatal(err)
	}
	if _, ok := req.Questions[typesafe.QuestionSafetySpam]; ok {
		t.Fatal("spam switch off should omit question")
	}
	if _, ok := req.Questions[typesafe.QuestionSafetyFraud]; !ok {
		t.Fatal("fraud should remain")
	}
	if !strings.Contains(string(payload), `"schema_version": "mailboxboy.state.v1"`) {
		t.Fatal(string(payload))
	}
}
