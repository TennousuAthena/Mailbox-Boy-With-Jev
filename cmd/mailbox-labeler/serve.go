package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/gmailx"
	"mailbox-labeler/internal/mailbox"
	"mailbox-labeler/internal/typesafe"
)

type serveOpts struct {
	mode   string
	listen string
	poll   time.Duration
	apply  bool
	max    int64
	topic  string
	token  string
	idle   bool
}

func parseServeArgs(args []string) (serveOpts, error) {
	imapCfg := config.LoadIMAPConfig()
	o := serveOpts{
		mode:   config.EnvFirst("MAILBOX_LABELER_MODE", "MAILBOXBOY_MODE"),
		listen: config.EnvOrAny(":8080", "MAILBOX_LABELER_LISTEN", "MAILBOXBOY_LISTEN"),
		poll:   config.EnvDurationAny(5*time.Second, "MAILBOX_LABELER_POLL", "MAILBOXBOY_POLL"),
		apply:  true,
		max:    50,
		topic:  strings.TrimSpace(os.Getenv("GMAIL_PUBSUB_TOPIC")),
		token:  config.EnvFirst("MAILBOX_LABELER_WEBHOOK_TOKEN", "MAILBOXBOY_WEBHOOK_TOKEN"),
		idle:   imapCfg.Idle,
	}
	if raw, rest, ok := flagVal(args, "--mode"); ok {
		o.mode = strings.TrimSpace(raw)
		args = rest
	}
	if raw, rest, ok := flagVal(args, "--listen"); ok {
		o.listen = raw
		args = rest
	}
	if raw, rest, ok := flagVal(args, "--poll"); ok {
		d, err := time.ParseDuration(raw)
		if err != nil {
			return o, fmt.Errorf("invalid --poll: %w", err)
		}
		o.poll = d
		args = rest
	}
	if raw, rest, ok := flagVal(args, "--max"); ok {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return o, err
		}
		o.max = n
		args = rest
	}
	if raw, rest, ok := flagVal(args, "--topic"); ok {
		o.topic = strings.TrimSpace(raw)
		args = rest
	}
	args, noApply := hasFlag(args, "--no-apply")
	if noApply {
		o.apply = false
	}
	args, apply := hasFlag(args, "--apply")
	if apply {
		o.apply = true
	}
	args, noIdle := hasFlag(args, "--no-idle")
	if noIdle {
		o.idle = false
	}
	args, idleFlag := hasFlag(args, "--idle")
	if idleFlag {
		o.idle = true
	}
	if len(args) > 0 {
		return o, fmt.Errorf("unexpected extra arguments: %s", strings.Join(args, " "))
	}
	resolved, err := config.ResolveMode(o.mode)
	if err != nil {
		return o, err
	}
	o.mode = resolved
	return o, nil
}

type liveServer struct {
	opts         serveOpts
	mb           mailbox.Client
	info         mailbox.Info
	kick         chan struct{}
	mu           sync.Mutex
	lastSync     time.Time
	lastErr      string
	watchExp     time.Time
	idleActive   bool
	dryRunCursor string
}

func cmdServe(ctx context.Context, explicitMode string, args []string) error {
	if explicitMode != "" {
		args = append([]string{"--mode", explicitMode}, args...)
	}
	opts, err := parseServeArgs(args)
	if err != nil {
		return err
	}
	if _, err := typesafe.NewClient(); err != nil {
		return err
	}
	if err := config.EnsureDirs(); err != nil {
		return err
	}
	mb, err := openBackend(ctx, opts.mode)
	if err != nil {
		return err
	}
	defer mb.Close()

	info, err := mb.Info(ctx)
	if err != nil {
		info = mailbox.Info{Mode: mb.Mode()}
	}
	if opts.apply {
		if err := labelsEnsureWithClient(ctx, mb); err != nil {
			fmt.Fprintf(os.Stderr, "labels ensure: %v\n", err)
		}
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	s := &liveServer{
		opts: opts,
		mb:   mb,
		info: info,
		kick: make(chan struct{}, 1),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/status", s.handleStatus)
	mux.HandleFunc("/hooks/gmail", s.handleGmail)
	mux.HandleFunc("/hooks/sync", s.handleSync)

	httpSrv := &http.Server{Addr: opts.listen, Handler: mux}
	errCh := make(chan error, 1)
	go func() {
		fmt.Fprintf(os.Stderr, "mailbox-labeler serve mode=%s strategy=%s listen=%s poll=%s apply=%v topic=%q idle=%v\n",
			info.Mode, info.Strategy, opts.listen, opts.poll, opts.apply, opts.topic, opts.idle)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	if opts.topic != "" {
		if pw, ok := mb.(mailbox.PushWatcher); ok {
			if err := s.registerWatch(ctx, pw); err != nil {
				fmt.Fprintf(os.Stderr, "gmail watch: %v (continuing with poll/webhook)\n", err)
			}
		} else {
			fmt.Fprintf(os.Stderr, "GMAIL_PUBSUB_TOPIC ignored in %s mode\n", mb.Mode())
		}
	}

	if opts.idle {
		if iw, ok := mb.(mailbox.IdleWatcher); ok {
			go s.runIdle(ctx, iw)
		}
	}

	s.request()
	go s.loop(ctx)

	select {
	case <-ctx.Done():
	case err := <-errCh:
		stop()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		return err
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return httpSrv.Shutdown(shutCtx)
}

func (s *liveServer) runIdle(ctx context.Context, iw mailbox.IdleWatcher) {
	s.mu.Lock()
	s.idleActive = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.idleActive = false
		s.mu.Unlock()
	}()
	if err := iw.WatchIdle(ctx, s.request); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "imap idle stopped: %v (continuing with poll)\n", err)
	}
}

func (s *liveServer) loop(ctx context.Context) {
	var pollC <-chan time.Time
	if s.opts.poll > 0 {
		t := time.NewTicker(s.opts.poll)
		defer t.Stop()
		pollC = t.C
	}
	var watchC <-chan time.Time
	pw, hasPush := s.mb.(mailbox.PushWatcher)
	if s.opts.topic != "" && hasPush {
		w := time.NewTicker(24 * time.Hour)
		defer w.Stop()
		watchC = w.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-pollC:
			s.syncOnce(ctx)
		case <-s.kick:
			s.syncOnce(ctx)
		case <-watchC:
			if err := s.registerWatch(ctx, pw); err != nil {
				fmt.Fprintf(os.Stderr, "gmail watch renew: %v\n", err)
			}
		}
	}
}

func (s *liveServer) request() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *liveServer) syncOnce(ctx context.Context) {
	var previewCursor *string
	if !s.opts.apply {
		s.mu.Lock()
		cur := s.dryRunCursor
		s.mu.Unlock()
		previewCursor = &cur
	}
	summary, err := runSyncWithCheckpoint(ctx, s.mb, s.opts.max, time.Time{}, config.Concurrency(), s.opts.apply, false, true, true, nil, previewCursor)
	s.mu.Lock()
	s.lastSync = time.Now()
	if err != nil {
		s.lastErr = err.Error()
		s.mu.Unlock()
		fmt.Fprintf(os.Stderr, "sync: %v\n", err)
		return
	}
	if previewCursor != nil && *previewCursor != "" {
		s.dryRunCursor = *previewCursor
	}
	s.lastErr = ""
	s.mu.Unlock()
	if summary.Processed > 0 || summary.Skipped > 0 || summary.Failed > 0 {
		fmt.Printf("classified %d messages (skipped=%d applied=%d failed=%d); mode=%s pack_mode=%s cursor=%s apply=%v\n",
			summary.Processed, summary.Skipped, summary.Applied, summary.Failed, summary.Mode, summary.PackMode, summary.Cursor, summary.Apply)
	}
}

func (s *liveServer) registerWatch(ctx context.Context, pw mailbox.PushWatcher) error {
	_, exp, err := pw.Watch(ctx, s.opts.topic)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.watchExp = exp
	s.mu.Unlock()
	fmt.Fprintf(os.Stderr, "gmail watch registered; expires %s\n", exp.Format(time.RFC3339))
	return nil
}

func (s *liveServer) authorized(r *http.Request) bool {
	want := s.opts.token
	if want == "" {
		return true
	}
	if r.URL.Query().Get("token") == want {
		return true
	}
	if r.Header.Get("X-Mailbox-Labeler-Token") == want || r.Header.Get("X-MailboxBoy-Token") == want {
		return true
	}
	auth := r.Header.Get("Authorization")
	return strings.EqualFold(strings.TrimSpace(auth), "Bearer "+want)
}

func (s *liveServer) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "ok\n")
}

func (s *liveServer) handleStatus(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":            s.lastErr == "",
		"mode":          s.opts.mode,
		"backend":       s.info.Backend,
		"strategy":      s.info.Strategy,
		"idle_active":   s.idleActive,
		"apply":         s.opts.apply,
		"poll":          s.opts.poll.String(),
		"last_sync":     s.lastSync.Format(time.RFC3339),
		"last_error":    s.lastErr,
		"watch_expires": expireString(s.watchExp),
	})
}

func expireString(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

func (s *liveServer) handleSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	s.request()
	w.WriteHeader(http.StatusNoContent)
}

func (s *liveServer) handleGmail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	if len(strings.TrimSpace(string(body))) > 0 {
		if _, err := gmailx.ParsePush(body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	s.request()
	w.WriteHeader(http.StatusNoContent)
}
