package gmailx

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/mail"
)

type Client struct {
	svc *gmail.Service
}

func LoadOAuthConfig(credPath string) (*oauth2.Config, error) {
	b, err := os.ReadFile(credPath)
	if err != nil {
		return nil, fmt.Errorf("read Gmail credentials %s: %w", credPath, err)
	}
	cfg, err := google.ConfigFromJSON(b, gmail.GmailModifyScope)
	if err != nil {
		return nil, fmt.Errorf("parse Gmail credentials: %w", err)
	}
	return cfg, nil
}

func TokenFromFile(path string) (*oauth2.Token, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tok := &oauth2.Token{}
	if err := json.NewDecoder(f).Decode(tok); err != nil {
		return nil, err
	}
	return tok, nil
}

func SaveToken(path string, tok *oauth2.Token) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	return json.NewEncoder(f).Encode(tok)
}

func AuthFromWeb(ctx context.Context, cfg *oauth2.Config) (*oauth2.Token, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	// Desktop client JSON lists http://localhost; 127.0.0.1 often never receives the code.
	redirect := fmt.Sprintf("http://localhost:%d/", port)
	cfg.RedirectURL = redirect
	codeCh := make(chan string, 1)
	errCh := make(chan error, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if e := r.URL.Query().Get("error"); e != "" {
			errCh <- fmt.Errorf("oauth error: %s", e)
			fmt.Fprint(w, "Authorization failed. You can close this tab.")
			return
		}
		code := r.URL.Query().Get("code")
		if code == "" {
			http.Error(w, "missing code", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, "Mailbox-Labeler is authorized. You can close this tab.")
		codeCh <- code
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	url := cfg.AuthCodeURL("state-token", oauth2.AccessTypeOffline, oauth2.ApprovalForce)
	fmt.Fprintf(os.Stderr, "Open this URL in a browser:\n%s\n", url)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case err := <-errCh:
		return nil, err
	case code := <-codeCh:
		return cfg.Exchange(ctx, code)
	}
}

func New(ctx context.Context) (*Client, error) {
	oauthCfg, err := LoadOAuthConfig(config.CredentialsPath())
	if err != nil {
		return nil, err
	}
	path := config.TokenPath()
	tok, err := TokenFromFile(path)
	if err != nil {
		return nil, fmt.Errorf("gmail token missing; run mailbox-labeler auth: %w", err)
	}
	httpClient := oauth2.NewClient(ctx, &savingTokenSource{
		src:  oauthCfg.TokenSource(ctx, tok),
		path: path,
	})
	svc, err := gmail.NewService(ctx, option.WithHTTPClient(httpClient))
	if err != nil {
		return nil, err
	}
	return &Client{svc: svc}, nil
}

type savingTokenSource struct {
	src  oauth2.TokenSource
	path string
	mu   sync.Mutex
	last string
}

func (s *savingTokenSource) Token() (*oauth2.Token, error) {
	tok, err := s.src.Token()
	if err != nil {
		return nil, err
	}
	if tok == nil {
		return tok, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if tok.AccessToken == s.last {
		return tok, nil
	}
	if err := SaveToken(s.path, tok); err != nil {
		return tok, nil
	}
	s.last = tok.AccessToken
	return tok, nil
}

func (c *Client) Watch(ctx context.Context, topic string) (uint64, time.Time, error) {
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return 0, time.Time{}, fmt.Errorf("Gmail Pub/Sub topic is empty")
	}
	resp, err := c.svc.Users.Watch("me", &gmail.WatchRequest{
		TopicName:         topic,
		LabelIds:          []string{"INBOX"},
		LabelFilterAction: "include",
	}).Context(ctx).Do()
	if err != nil {
		return 0, time.Time{}, err
	}
	exp := time.Time{}
	if resp.Expiration > 0 {
		exp = time.UnixMilli(resp.Expiration)
	}
	return resp.HistoryId, exp, nil
}

func NewHTTP(ctx context.Context, hc *http.Client) (*Client, error) {
	svc, err := gmail.NewService(ctx, option.WithHTTPClient(hc))
	if err != nil {
		return nil, err
	}
	return &Client{svc: svc}, nil
}

type Message struct {
	ID        string
	ThreadID  string
	HistoryID uint64
	LabelIDs  []string
	Email     mail.Email
}

func (c *Client) ProfileHistoryID(ctx context.Context) (uint64, error) {
	p, err := c.svc.Users.GetProfile("me").Context(ctx).Do()
	if err != nil {
		return 0, err
	}
	return p.HistoryId, nil
}

func (c *Client) ListRecentIDs(ctx context.Context, max int64) ([]string, uint64, error) {
	if max <= 0 {
		max = 50
	}
	r, err := c.svc.Users.Messages.List("me").Context(ctx).LabelIds("INBOX").MaxResults(max).Do()
	if err != nil {
		return nil, 0, err
	}
	ids := make([]string, 0, len(r.Messages))
	for _, m := range r.Messages {
		ids = append(ids, m.Id)
	}
	hist, err := c.ProfileHistoryID(ctx)
	if err != nil {
		return ids, 0, err
	}
	return ids, hist, nil
}

func (c *Client) HistoryAddedIDs(ctx context.Context, start uint64) ([]string, uint64, error) {
	call := c.svc.Users.History.List("me").StartHistoryId(start).HistoryTypes("messageAdded").Context(ctx)
	seen := map[string]struct{}{}
	var ids []string
	var last uint64 = start
	err := call.Pages(ctx, func(r *gmail.ListHistoryResponse) error {
		if r.HistoryId != 0 {
			last = r.HistoryId
		}
		for _, h := range r.History {
			for _, m := range h.MessagesAdded {
				if m.Message == nil || m.Message.Id == "" {
					continue
				}
				if _, ok := seen[m.Message.Id]; ok {
					continue
				}
				seen[m.Message.Id] = struct{}{}
				ids = append(ids, m.Message.Id)
			}
		}
		return nil
	})
	if err != nil {
		if isNotFound(err) {
			return nil, 0, errHistoryExpired
		}
		return nil, 0, err
	}
	return ids, last, nil
}

var errHistoryExpired = fmt.Errorf("gmail history id expired")

func HistoryExpired(err error) bool {
	return err != nil && (err == errHistoryExpired || isNotFound(err))
}

func isNotFound(err error) bool {
	var gerr *googleapi.Error
	return errors.As(err, &gerr) && gerr.Code == 404
}

func (c *Client) Fetch(ctx context.Context, id string) (Message, error) {
	raw, err := c.svc.Users.Messages.Get("me", id).Format("raw").Context(ctx).Do()
	if err != nil {
		return Message{}, err
	}
	decoded, err := base64.URLEncoding.DecodeString(raw.Raw)
	if err != nil {
		decoded, err = base64.RawURLEncoding.DecodeString(raw.Raw)
		if err != nil {
			return Message{}, fmt.Errorf("decode raw message: %w", err)
		}
	}
	eml, err := mail.ParseEML(decoded)
	if err != nil {
		return Message{}, err
	}
	return Message{
		ID:        raw.Id,
		ThreadID:  raw.ThreadId,
		HistoryID: raw.HistoryId,
		LabelIDs:  raw.LabelIds,
		Email:     eml,
	}, nil
}

func HasSpam(labelIDs []string) bool {
	for _, id := range labelIDs {
		if id == "SPAM" {
			return true
		}
	}
	return false
}

func (c *Client) EnsureLabels(ctx context.Context, names []string) (map[string]string, error) {
	existing, err := c.svc.Users.Labels.List("me").Context(ctx).Do()
	if err != nil {
		return nil, err
	}
	byName := map[string]string{}
	for _, l := range existing.Labels {
		byName[l.Name] = l.Id
	}
	uniq := make([]string, 0, len(names))
	seen := map[string]struct{}{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		uniq = append(uniq, name)
	}
	sort.Slice(uniq, func(i, j int) bool {
		return strings.Count(uniq[i], "/") < strings.Count(uniq[j], "/")
	})
	for _, name := range uniq {
		if _, ok := byName[name]; ok {
			continue
		}
		created, err := c.svc.Users.Labels.Create("me", &gmail.Label{
			Name:                  name,
			LabelListVisibility:   "labelShow",
			MessageListVisibility: "show",
		}).Context(ctx).Do()
		if err != nil {
			return nil, fmt.Errorf("create label %s: %w", name, err)
		}
		byName[name] = created.Id
	}
	return byName, nil
}

func (c *Client) StripLabel(ctx context.Context, name string) (int, error) {
	return c.StripLabelWhere(ctx, name, name)
}

func (c *Client) StripLabelWhere(ctx context.Context, removeName, amongName string) (int, error) {
	removeName = strings.TrimSpace(removeName)
	amongName = strings.TrimSpace(amongName)
	if removeName == "" {
		return 0, fmt.Errorf("label name is required")
	}
	if amongName == "" {
		amongName = removeName
	}
	existing, err := c.svc.Users.Labels.List("me").Context(ctx).Do()
	if err != nil {
		return 0, err
	}
	byName := map[string]string{}
	for _, l := range existing.Labels {
		byName[l.Name] = l.Id
	}
	removeID, ok := byName[removeName]
	if !ok {
		return 0, nil
	}
	amongID, ok := byName[amongName]
	if !ok {
		return 0, nil
	}
	n := 0
	pageToken := ""
	for {
		call := c.svc.Users.Messages.List("me").LabelIds(amongID).MaxResults(100).Context(ctx)
		if pageToken != "" {
			call = call.PageToken(pageToken)
		}
		r, err := call.Do()
		if err != nil {
			return n, err
		}
		for _, m := range r.Messages {
			if m.Id == "" {
				continue
			}
			_, err := c.svc.Users.Messages.Modify("me", m.Id, &gmail.ModifyMessageRequest{
				RemoveLabelIds: []string{removeID},
			}).Context(ctx).Do()
			if err != nil {
				return n, fmt.Errorf("remove %s from %s: %w", removeName, m.Id, err)
			}
			n++
		}
		if r.NextPageToken == "" {
			break
		}
		pageToken = r.NextPageToken
	}
	return n, nil
}

func (c *Client) Apply(ctx context.Context, messageID string, addNames, removeSystem []string, nameToID map[string]string) error {
	mod := &gmail.ModifyMessageRequest{}
	for _, name := range addNames {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		id, ok := nameToID[name]
		if !ok {
			return fmt.Errorf("unknown gmail label %q", name)
		}
		mod.AddLabelIds = append(mod.AddLabelIds, id)
	}
	mod.RemoveLabelIds = append(mod.RemoveLabelIds, removeSystem...)
	if len(mod.AddLabelIds) == 0 && len(mod.RemoveLabelIds) == 0 {
		return nil
	}
	_, err := c.svc.Users.Messages.Modify("me", messageID, mod).Context(ctx).Do()
	return err
}

func (c *Client) GetMeta(ctx context.Context, id string) (labelIDs []string, err error) {
	m, err := c.svc.Users.Messages.Get("me", id).Format("minimal").Context(ctx).Do()
	if err != nil {
		return nil, err
	}
	return m.LabelIds, nil
}
