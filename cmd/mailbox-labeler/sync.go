package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"mailbox-labeler/internal/app"
	"mailbox-labeler/internal/classify"
	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/gmailx"
	"mailbox-labeler/internal/mailbox"
	"mailbox-labeler/internal/policy"
	"mailbox-labeler/internal/store"
	"mailbox-labeler/internal/typesafe"
)

func cmdAuth(ctx context.Context, explicitMode string, args []string) error {
	if m, _, ok := flagVal(args, "--mode"); ok && explicitMode == "" {
		explicitMode = m
	}
	mode, err := config.ResolveMode(explicitMode)
	if err != nil {
		return err
	}
	if mode == config.ModeIMAP {
		mb, err := openBackend(ctx, mode)
		if err != nil {
			return err
		}
		defer mb.Close()
		info, err := mb.Info(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("imap auth ok: host=%s user=%s strategy=%s delimiter=%q spam=%q caps=%s\n",
			info.Backend, info.Account, info.Strategy, info.Delimiter, info.SpamMailbox, strings.Join(info.Capabilities, ","))
		return nil
	}

	if err := config.EnsureDirs(); err != nil {
		return err
	}
	oauthCfg, err := gmailx.LoadOAuthConfig(config.CredentialsPath())
	if err != nil {
		return fmt.Errorf("%w\nPlace a Desktop OAuth client JSON at %s\nTip: use Google Cloud Personal Mode (https://console.cloud.google.com/auth/overview/personal?apis=ws&clientType=desktop), or switch to IMAP mode with MAILBOX_LABELER_MODE=imap + IMAP_HOST/IMAP_USER/IMAP_PASS", err, config.CredentialsPath())
	}
	tok, err := gmailx.AuthFromWeb(ctx, oauthCfg)
	if err != nil {
		return err
	}
	if err := gmailx.SaveToken(config.TokenPath(), tok); err != nil {
		return err
	}
	fmt.Println("saved token to", config.TokenPath())
	return nil
}

func parseSinceFlag(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	if strings.HasSuffix(strings.ToLower(raw), "d") {
		daysStr := strings.TrimSuffix(strings.ToLower(raw), "d")
		days, err := strconv.Atoi(daysStr)
		if err != nil || days <= 0 {
			return time.Time{}, fmt.Errorf("invalid --since duration %q (use e.g. 7d, 60d, or 2026-10-18)", raw)
		}
		now := time.Now()
		return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -days), nil
	}
	for _, layout := range []string{"2006-01-02", time.RFC3339} {
		if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid --since %q (use YYYY-MM-DD or Nd like 7d, 60d)", raw)
}

func cmdSync(ctx context.Context, explicitMode string, args []string) error {
	if m, rest, ok := flagVal(args, "--mode"); ok {
		if explicitMode == "" {
			explicitMode = m
		}
		args = rest
	}
	max := int64(50)
	hasMax := false
	if raw, rest, ok := flagVal(args, "--max"); ok {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return err
		}
		max = n
		hasMax = true
		args = rest
	}
	var since time.Time
	if raw, rest, ok := flagVal(args, "--since"); ok {
		t, err := parseSinceFlag(raw)
		if err != nil {
			return err
		}
		since = t
		if !hasMax {
			max = 0 // no cap when --since is specified without --max
		}
		args = rest
	}
	concurrency := config.Concurrency()
	if raw, rest, ok := flagVal(args, "--concurrency"); ok {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return fmt.Errorf("invalid --concurrency %q", raw)
		}
		concurrency = n
		args = rest
	}
	args, apply := hasFlag(args, "--apply")
	args, full := hasFlag(args, "--full")
	_, asJSON := hasFlag(args, "--json")

	mb, err := openBackend(ctx, explicitMode)
	if err != nil {
		return err
	}
	defer mb.Close()
	summary, err := runSync(ctx, mb, max, since, concurrency, apply, full, false, asJSON, nil)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSONStdout(summary)
	}
	fmt.Printf("classified %d messages (skipped=%d applied=%d failed=%d); mode=%s pack_mode=%s cursor=%s apply=%v\n",
		summary.Processed, summary.Skipped, summary.Applied, summary.Failed, summary.Mode, summary.PackMode, summary.Cursor, summary.Apply)
	return nil
}

func cmdRun(ctx context.Context, explicitMode string, args []string) error {
	return cmdSync(ctx, explicitMode, args)
}

type SyncItemSummary struct {
	ID          string   `json:"id"`
	From        string   `json:"from"`
	Subject     string   `json:"subject"`
	Date        string   `json:"date"`
	Labels      []string `json:"labels"`
	DumpToSpam  bool     `json:"dump_to_spam"`
	NeedsReview bool     `json:"needs_review"`
	Notes       []string `json:"notes,omitempty"`
}

type SyncSummary struct {
	Mode        string            `json:"mode"`
	PackMode    string            `json:"pack_mode"`
	PackVersion string            `json:"pack_version"`
	Apply       bool              `json:"apply"`
	Cursor      string            `json:"cursor"`
	Processed   int               `json:"processed"`
	Skipped     int               `json:"skipped"`
	Applied     int               `json:"applied"`
	Failed      int               `json:"failed"`
	LabelCounts map[string]int    `json:"label_counts,omitempty"`
	Items       []SyncItemSummary `json:"items,omitempty"`
}

func writeJSONStdout(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

var errSyncPreflightRequired = errors.New("run mailbox_sync with apply=false for the current mailbox and sync scope before using apply=true")

type syncScope struct {
	cursorKey   string
	account     string
	savedCursor string
	nextCursor  string
	pack        string
	max         int64
	since       time.Time
	full        bool
}

type syncPreflight struct {
	scope *syncScope
	ids   []string
}

func runSync(ctx context.Context, mb mailbox.Client, max int64, since time.Time, concurrency int, apply, full, fromNow, quiet bool, preflight *syncPreflight) (SyncSummary, error) {
	return runSyncWithCheckpoint(ctx, mb, max, since, concurrency, apply, full, fromNow, quiet, preflight, nil)
}

func runSyncWithCheckpoint(ctx context.Context, mb mailbox.Client, max int64, since time.Time, concurrency int, apply, full, fromNow, quiet bool, preflight *syncPreflight, previewCursor *string) (SyncSummary, error) {
	doc, err := app.LoadTaxonomy()
	if err != nil {
		return SyncSummary{}, err
	}
	db, err := store.Open(config.DatabasePath())
	if err != nil {
		return SyncSummary{}, err
	}
	defer db.Close()

	cursorKey := mb.CursorKey()
	var savedCursor string
	if !apply && previewCursor != nil && *previewCursor != "" {
		savedCursor = *previewCursor
	} else if since.IsZero() && !full || preflight != nil {
		savedCursor, err = db.Meta(cursorKey)
		if err != nil {
			return SyncSummary{}, err
		}
	}
	listMax := max
	if !since.IsZero() && max > 0 && max < math.MaxInt64 {
		listMax++
	}
	ids, nextCursor, err := nextMessageIDs(ctx, mb, savedCursor, listMax, since, full, fromNow && (apply || previewCursor != nil))
	if err != nil {
		return SyncSummary{}, err
	}
	truncated := !since.IsZero() && max > 0 && int64(len(ids)) > max
	if truncated {
		ids = ids[:max]
	}
	pack := classify.EffectivePackVersion(doc)
	scope := syncScope{
		cursorKey: cursorKey, savedCursor: savedCursor, nextCursor: nextCursor,
		pack: pack, max: max, since: since.UTC(), full: full,
	}
	if preflight != nil {
		if mb.Mode() == config.ModeStandalone {
			info, err := mb.Info(ctx)
			if err != nil {
				return SyncSummary{}, err
			}
			scope.account = info.Account
		}
		if apply {
			if preflight.scope == nil || *preflight.scope != scope || !slices.Equal(preflight.ids, ids) {
				return SyncSummary{}, errSyncPreflightRequired
			}
			*preflight = syncPreflight{}
		}
	}

	var (
		processed   int
		skipped     int
		applied     int
		failed      int
		firstErr    error
		labelCounts = map[string]int{}
		items       = make([]SyncItemSummary, 0, minInt(len(ids), 50))
	)
	continueOnErr := !since.IsZero() || (full && len(ids) > 1)

	if len(ids) > 0 {
		client, err := typesafe.NewClient()
		if err != nil {
			return SyncSummary{}, err
		}
		if apply {
			if err := mb.EnsureLabels(ctx, app.CollectGmailNames(doc)); err != nil {
				return SyncSummary{}, err
			}
		}
		total := len(ids)
		started := time.Now()
		if concurrency <= 0 {
			concurrency = 1
		}
		if concurrency > total {
			concurrency = total
		}
		if !quiet && total > 1 {
			fmt.Fprintf(os.Stderr, "syncing %d messages (mode=%s pack_mode=%s concurrency=%d apply=%v)\n",
				total, mb.Mode(), config.PackMode(), concurrency, apply)
		}

		// Filter already-classified IDs upfront so we don't spawn unnecessary fetches.
		pending := make([]string, 0, total)
		for _, id := range ids {
			existing, ok, err := db.Get(id)
			if err != nil {
				return SyncSummary{}, err
			}
			if ok && existing.PackVersion == pack {
				skipped++
				continue
			}
			pending = append(pending, id)
		}

		if len(pending) > 0 {
			workCtx, cancel := context.WithCancel(ctx)
			defer cancel()

			var (
				stateMu sync.Mutex
				done    int
			)
			recordErr := func(stage, id string, err error) {
				stateMu.Lock()
				defer stateMu.Unlock()
				if continueOnErr {
					failed++
					done++
					fmt.Fprintf(os.Stderr, "[%d/%d] %s error on %s: %v (continuing)\n", done+skipped, total, stage, id, err)
					return
				}
				if firstErr == nil {
					firstErr = err
					cancel()
				}
			}

			workers := concurrency
			if workers > len(pending) {
				workers = len(pending)
			}

			if bf, hasBatchFetch := mb.(mailbox.BatchFetcher); hasBatchFetch && len(pending) > 1 {
				// 3-stage streaming batch pipeline (used by IMAP):
				// Stage 1: FetchBatch(16) prefetches ahead on 1 IMAP round-trip per chunk.
				// Stage 2: N classifier goroutines saturate local StartLux/oMLX continuously.
				// Stage 3: ApplyBatch(8) groups label writes (1 UID COPY per label) + persists to SQLite.
				const fetchBatchSize = 16
				fetchedCh := make(chan mailbox.Message, fetchBatchSize*2)
				type classifiedItem struct {
					msg  mailbox.Message
					resp *typesafe.Response
					dec  policy.Decision
				}
				classBuf := workers * 2
				if classBuf < 16 {
					classBuf = 16
				}
				classifiedCh := make(chan classifiedItem, classBuf)

				var fetchWG sync.WaitGroup
				fetchWG.Add(1)
				go func() {
					defer fetchWG.Done()
					defer close(fetchedCh)
					for start := 0; start < len(pending); start += fetchBatchSize {
						if workCtx.Err() != nil {
							return
						}
						end := start + fetchBatchSize
						if end > len(pending) {
							end = len(pending)
						}
						chunk := pending[start:end]
						fetched, err := bf.FetchBatch(workCtx, chunk)
						if err != nil {
							if workCtx.Err() != nil {
								return
							}
							fetched = nil
						}
						for _, id := range chunk {
							if workCtx.Err() != nil {
								return
							}
							m, ok := fetched[id]
							if !ok {
								var ferr error
								m, ferr = mb.Fetch(workCtx, id)
								if ferr != nil {
									recordErr("fetch", id, ferr)
									if !continueOnErr {
										return
									}
									continue
								}
							}
							if m.IsSpam {
								stateMu.Lock()
								skipped++
								stateMu.Unlock()
								continue
							}
							select {
							case fetchedCh <- m:
							case <-workCtx.Done():
								return
							}
						}
					}
				}()

				var classifyWG sync.WaitGroup
				classifyWG.Add(workers)
				for i := 0; i < workers; i++ {
					go func() {
						defer classifyWG.Done()
						for msg := range fetchedCh {
							if workCtx.Err() != nil {
								return
							}
							_, resp, dec, err := classify.Run(workCtx, doc, msg.Email, client)
							if err != nil {
								if workCtx.Err() != nil {
									return
								}
								recordErr("classify", msg.ID, err)
								if !continueOnErr {
									return
								}
								continue
							}
							select {
							case classifiedCh <- classifiedItem{msg: msg, resp: resp, dec: dec}:
							case <-workCtx.Done():
								return
							}
						}
					}()
				}
				go func() {
					classifyWG.Wait()
					close(classifiedCh)
				}()

				ba, hasBatchApply := mb.(mailbox.BatchApplier)
				applyBatchSize := 8
				if !apply || !hasBatchApply {
					applyBatchSize = 1
				}

				flushBatch := func(batch []classifiedItem) {
					if len(batch) == 0 || workCtx.Err() != nil {
						return
					}
					applyFailed := map[string]error{}
					if apply {
						reqItems := make([]mailbox.BatchApplyItem, 0, len(batch))
						for _, it := range batch {
							req := buildApplyRequest(it.dec, nil)
							if len(req.AddLabels) == 0 && len(req.RemoveLabels) == 0 && !req.DumpToSpam && !req.RemoveInbox {
								continue
							}
							reqItems = append(reqItems, mailbox.BatchApplyItem{ID: it.msg.ID, Req: req})
						}
						if len(reqItems) > 0 {
							if hasBatchApply {
								failedMap, err := ba.ApplyBatch(workCtx, reqItems)
								if err != nil {
									for _, ri := range reqItems {
										if aerr := mb.Apply(workCtx, ri.ID, ri.Req); aerr != nil {
											applyFailed[ri.ID] = aerr
										}
									}
								} else {
									for id, aerr := range failedMap {
										applyFailed[id] = aerr
									}
								}
							} else {
								for _, ri := range reqItems {
									if aerr := mb.Apply(workCtx, ri.ID, ri.Req); aerr != nil {
										applyFailed[ri.ID] = aerr
									}
								}
							}
						}
					}
					for _, it := range batch {
						if aerr, bad := applyFailed[it.msg.ID]; bad {
							recordErr("apply", it.msg.ID, aerr)
							if !continueOnErr {
								return
							}
							continue
						}
						didApply := apply && (len(it.dec.Labels) > 0 || it.dec.DumpToSpam || it.dec.RemoveInbox)
						if didApply {
							fmt.Fprintf(os.Stderr, "applied labels to %s (%s)\n", it.msg.ID, mb.Mode())
						}
						printDecision(it.msg.ID, it.msg.Email, doc, it.resp, it.dec)
						if apply {
							if serr := upsertClassification(db, doc, it.msg.ID, it.msg.ThreadID, it.msg.Cursor, it.msg.Email, it.resp, it.dec); serr != nil {
								recordErr("store", it.msg.ID, serr)
								if !continueOnErr {
									return
								}
								continue
							}
						}
						stateMu.Lock()
						processed++
						if didApply {
							applied++
						}
						for _, lbl := range it.dec.Labels {
							labelCounts[lbl]++
						}
						if len(items) < 50 {
							items = append(items, SyncItemSummary{
								ID:          it.msg.ID,
								From:        it.msg.Email.FromAddress,
								Subject:     it.msg.Email.Subject,
								Date:        it.msg.Email.Date,
								Labels:      it.dec.Labels,
								DumpToSpam:  it.dec.DumpToSpam,
								NeedsReview: it.dec.NeedsReview,
								Notes:       it.dec.Notes,
							})
						}
						done++
						if total >= 10 && (done+skipped == total || done%10 == 0) {
							elapsed := time.Since(started).Round(time.Second)
							rate := float64(done) / maxFloat(time.Since(started).Seconds(), 0.1)
							fmt.Fprintf(os.Stderr, "progress [%d/%d] processed=%d skipped=%d applied=%d failed=%d elapsed=%s (%.2f msg/s)\n",
								done+skipped, total, processed, skipped, applied, failed, elapsed, rate)
						}
						stateMu.Unlock()
					}
				}

				var (
					batch      []classifiedItem
					flushTimer *time.Timer
					flushC     <-chan time.Time
				)
				stopTimer := func() {
					if flushTimer != nil {
						if !flushTimer.Stop() {
							select {
							case <-flushTimer.C:
							default:
							}
						}
						flushTimer = nil
						flushC = nil
					}
				}
			drainLoop:
				for {
					select {
					case it, ok := <-classifiedCh:
						if !ok {
							stopTimer()
							flushBatch(batch)
							break drainLoop
						}
						batch = append(batch, it)
						if len(batch) >= applyBatchSize {
							stopTimer()
							flushBatch(batch)
							batch = batch[:0]
						} else {
							stopTimer()
							flushTimer = time.NewTimer(2 * time.Second)
							flushC = flushTimer.C
						}
					case <-flushC:
						flushTimer = nil
						flushC = nil
						flushBatch(batch)
						batch = batch[:0]
					}
				}
				fetchWG.Wait()
			} else {
				jobs := make(chan string, len(pending))
				for _, id := range pending {
					jobs <- id
				}
				close(jobs)

				var wg sync.WaitGroup
				worker := func() {
					defer wg.Done()
					for id := range jobs {
						if workCtx.Err() != nil {
							return
						}
						msg, err := mb.Fetch(workCtx, id)
						if err != nil {
							recordErr("fetch", id, err)
							continue
						}
						if msg.IsSpam {
							stateMu.Lock()
							skipped++
							stateMu.Unlock()
							continue
						}
						_, resp, dec, err := classify.Run(workCtx, doc, msg.Email, client)
						if err != nil {
							recordErr("classify", id, err)
							continue
						}

						didApply := false
						if apply {
							if err := applyDecisionWithClient(workCtx, mb, doc, msg.ID, dec, nil); err != nil {
								recordErr("apply", msg.ID, err)
								continue
							}
							didApply = len(dec.Labels) > 0 || dec.DumpToSpam || dec.RemoveInbox
						}

						stateMu.Lock()
						printDecision(msg.ID, msg.Email, doc, resp, dec)
						var storeErr error
						if apply {
							storeErr = upsertClassification(db, doc, msg.ID, msg.ThreadID, msg.Cursor, msg.Email, resp, dec)
						}
						if storeErr != nil {
							if continueOnErr {
								failed++
								fmt.Fprintf(os.Stderr, "store error on %s: %v\n", msg.ID, storeErr)
							} else if firstErr == nil {
								firstErr = storeErr
								cancel()
							}
						} else {
							processed++
							if didApply {
								applied++
							}
							for _, lbl := range dec.Labels {
								labelCounts[lbl]++
							}
							if len(items) < 50 {
								items = append(items, SyncItemSummary{
									ID:          msg.ID,
									From:        msg.Email.FromAddress,
									Subject:     msg.Email.Subject,
									Date:        msg.Email.Date,
									Labels:      dec.Labels,
									DumpToSpam:  dec.DumpToSpam,
									NeedsReview: dec.NeedsReview,
									Notes:       dec.Notes,
								})
							}
						}
						done++
						if total >= 10 && (done+skipped == total || done%10 == 0) {
							elapsed := time.Since(started).Round(time.Second)
							rate := float64(done) / maxFloat(time.Since(started).Seconds(), 0.1)
							fmt.Fprintf(os.Stderr, "progress [%d/%d] processed=%d skipped=%d applied=%d failed=%d elapsed=%s (%.2f msg/s)\n",
								done+skipped, total, processed, skipped, applied, failed, elapsed, rate)
						}
						stateMu.Unlock()
					}
				}

				wg.Add(workers)
				for i := 0; i < workers; i++ {
					go worker()
				}
				wg.Wait()
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return SyncSummary{}, err
	}
	if firstErr != nil {
		return SyncSummary{}, firstErr
	}
	complete := failed == 0 && processed+skipped == len(ids)
	if apply && !truncated && complete && nextCursor != "" {
		if err := db.SetMeta(cursorKey, nextCursor); err != nil {
			return SyncSummary{}, err
		}
	}
	if !apply && previewCursor != nil && !truncated && complete && nextCursor != "" {
		*previewCursor = nextCursor
	}
	if !apply && preflight != nil && complete {
		preflight.scope = &scope
		preflight.ids = ids
	}
	return SyncSummary{
		Mode:        mb.Mode(),
		PackMode:    config.PackMode(),
		PackVersion: pack,
		Apply:       apply,
		Cursor:      nextCursor,
		Processed:   processed,
		Skipped:     skipped,
		Applied:     applied,
		Failed:      failed,
		LabelCounts: labelCounts,
		Items:       items,
	}, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func nextMessageIDs(ctx context.Context, mb mailbox.Client, saved string, max int64, since time.Time, full, fromNow bool) ([]string, string, error) {
	if !since.IsZero() {
		return mb.ListIDsSince(ctx, since, max)
	}
	if full {
		return mb.ListRecentIDs(ctx, max)
	}
	if saved == "" {
		if fromNow {
			cur, err := mb.CurrentCursor(ctx)
			return nil, cur, err
		}
		return mb.ListRecentIDs(ctx, max)
	}
	ids, nextCursor, err := mb.AddedIDs(ctx, saved)
	if errors.Is(err, mailbox.ErrCursorExpired) {
		fmt.Fprintf(os.Stderr, "%s sync cursor expired (%v); doing a recent full list\n", mb.Mode(), err)
		return mb.ListRecentIDs(ctx, max)
	}
	return ids, nextCursor, err
}
