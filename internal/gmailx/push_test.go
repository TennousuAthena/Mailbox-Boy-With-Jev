package gmailx

import (
	"encoding/base64"
	"testing"
)

func TestParsePushRaw(t *testing.T) {
	n, err := ParsePush([]byte(`{"emailAddress":"a@b.c","historyId":"12345"}`))
	if err != nil {
		t.Fatal(err)
	}
	if n.EmailAddress != "a@b.c" || n.HistoryID != 12345 {
		t.Fatalf("%+v", n)
	}
}

func TestParsePushPubSub(t *testing.T) {
	inner := `{"emailAddress":"a@b.c","historyId":"99"}`
	data := base64.StdEncoding.EncodeToString([]byte(inner))
	n, err := ParsePush([]byte(`{"message":{"data":"` + data + `"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if n.HistoryID != 99 {
		t.Fatalf("%+v", n)
	}
}

func TestParsePushEmpty(t *testing.T) {
	n, err := ParsePush(nil)
	if err != nil || n.HistoryID != 0 {
		t.Fatalf("%+v %v", n, err)
	}
}
