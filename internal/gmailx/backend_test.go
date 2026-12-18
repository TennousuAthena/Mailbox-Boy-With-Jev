package gmailx

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"

	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/mailbox"
)

func TestBackendStandaloneAdapter(t *testing.T) {
	var lastModify gmail.ModifyMessageRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/profile"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"emailAddress": "tester@example.com",
				"historyId":    "12345",
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/history"):
			if r.URL.Query().Get("startHistoryId") == "1" {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{"code": 404, "message": "not found"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"historyId": "12350",
				"history": []map[string]any{
					{"messagesAdded": []map[string]any{{"message": map[string]any{"id": "msg-1"}}}},
				},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/labels"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"labels": []map[string]any{
					{"id": "Label_1", "name": "校园"},
					{"id": "Label_2", "name": "待复核"},
				},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages/msg-1/modify"):
			if err := json.NewDecoder(r.Body).Decode(&lastModify); err != nil {
				t.Error(err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "msg-1"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	svc, err := gmail.NewService(ctx, option.WithEndpoint(srv.URL), option.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	b := WrapBackend(&Client{svc: svc})

	if b.Mode() != config.ModeStandalone || b.CursorKey() != "history_id" {
		t.Fatalf("mode=%q cursorKey=%q", b.Mode(), b.CursorKey())
	}
	info, err := b.Info(ctx)
	if err != nil || info.Account != "tester@example.com" || info.Mode != config.ModeStandalone {
		t.Fatalf("info=%+v err=%v", info, err)
	}
	cur, err := b.CurrentCursor(ctx)
	if err != nil || cur != "12345" {
		t.Fatalf("cur=%q err=%v", cur, err)
	}
	ids, next, err := b.AddedIDs(ctx, "12345")
	if err != nil || len(ids) != 1 || ids[0] != "msg-1" || next != "12350" {
		t.Fatalf("added=%v next=%q err=%v", ids, next, err)
	}
	if _, _, err := b.AddedIDs(ctx, "1"); !errors.Is(err, mailbox.ErrCursorExpired) {
		t.Fatalf("expected ErrCursorExpired, got %v", err)
	}
	if err := b.Apply(ctx, "msg-1", mailbox.ApplyRequest{
		AddLabels:    []string{"校园"},
		RemoveLabels: []string{"待复核"},
		DumpToSpam:   true,
		RemoveInbox:  true,
	}); err != nil {
		t.Fatal(err)
	}
	if len(lastModify.AddLabelIds) != 2 || lastModify.AddLabelIds[0] != "Label_1" || lastModify.AddLabelIds[1] != "SPAM" {
		t.Fatalf("addLabelIds = %v", lastModify.AddLabelIds)
	}
	if len(lastModify.RemoveLabelIds) != 2 || lastModify.RemoveLabelIds[0] != "Label_2" || lastModify.RemoveLabelIds[1] != "INBOX" {
		t.Fatalf("removeLabelIds = %v", lastModify.RemoveLabelIds)
	}
}
