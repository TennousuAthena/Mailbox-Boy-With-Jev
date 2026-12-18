package eval_test

import (
	"path/filepath"
	"testing"

	"mailbox-labeler/internal/eval"
)

func TestLoadGolden(t *testing.T) {
	cases, err := eval.LoadGolden(filepath.Join("..", "..", "testdata", "golden.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) < 5 {
		t.Fatalf("got %d cases", len(cases))
	}
	var r eval.Report
	r.Add("en", []string{"校园"}, []string{"校园", "金融"}, false, false)
	if r.ByLabel["金融"].FP != 1 {
		t.Fatalf("%+v", r.ByLabel)
	}
	if r.ByLabel["校园"].TP != 1 {
		t.Fatalf("%+v", r.ByLabel)
	}
}
