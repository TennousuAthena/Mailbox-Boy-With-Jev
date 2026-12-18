package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"mailbox-labeler/internal/app"
	"mailbox-labeler/internal/classify"
	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/mail"
	"mailbox-labeler/internal/mailbox"
	"mailbox-labeler/internal/policy"
	"mailbox-labeler/internal/store"
	"mailbox-labeler/internal/taxonomy"
	"mailbox-labeler/internal/typesafe"
)

const (
	mcpServerName    = "mailbox-labeler"
	mcpServerVersion = "1.0.0"
	mcpDefaultProto  = "2024-11-05"
)

type ReviewItem struct {
	ID          string   `json:"id"`
	From        string   `json:"from"`
	Subject     string   `json:"subject"`
	Date        string   `json:"date"`
	Snippet     string   `json:"snippet,omitempty"`
	Labels      []string `json:"labels"`
	SpamScore   *float64 `json:"spam_score,omitempty"`
	FraudScore  *float64 `json:"fraud_score,omitempty"`
	Notes       []string `json:"notes,omitempty"`
	PackVersion string   `json:"pack_version,omitempty"`
}

func formatReviewItems(rows []store.Record) []ReviewItem {
	out := make([]ReviewItem, 0, len(rows))
	for _, r := range rows {
		item := ReviewItem{
			ID:          r.MessageID,
			From:        r.FromAddress,
			Subject:     r.Subject,
			Date:        r.Date,
			Snippet:     r.Snippet,
			Labels:      r.Labels,
			PackVersion: r.PackVersion,
		}
		if item.Labels == nil {
			item.Labels = []string{}
		}
		if r.AnswersJSON != "" {
			var resp typesafe.Response
			if err := json.Unmarshal([]byte(r.AnswersJSON), &resp); err == nil {
				if a, ok := resp.Answers[typesafe.QuestionSafetySpam]; ok && a.Noul != nil {
					v := *a.Noul
					item.SpamScore = &v
				}
				if a, ok := resp.Answers[typesafe.QuestionSafetyFraud]; ok && a.Noul != nil {
					v := *a.Noul
					item.FraudScore = &v
				}
			}
		}
		if r.DecisionJSON != "" {
			var dec policy.Decision
			if err := json.Unmarshal([]byte(r.DecisionJSON), &dec); err == nil && len(dec.Notes) > 0 {
				item.Notes = dec.Notes
			}
		}
		out = append(out, item)
	}
	return out
}

type StatusReport struct {
	Mode                string        `json:"mode"`
	BackendConnected    bool          `json:"backend_connected"`
	BackendError        string        `json:"backend_error,omitempty"`
	Backend             *mailbox.Info `json:"backend,omitempty"`
	DecisionEndpoint    string        `json:"decision_endpoint"`
	DecisionModel       string        `json:"decision_model"`
	DecisionAPIKeySet   bool          `json:"decision_api_key_set"`
	DecisionConfigError string        `json:"decision_config_error,omitempty"`
	PackMode            string        `json:"pack_mode"`
	BodyMode            string        `json:"body_mode"`
	BodyMaxChars        int           `json:"body_max_chars"`
	IncludeAuth         bool          `json:"include_auth"`
	Concurrency         int           `json:"concurrency"`
	Taxonomy            *TaxonomyInfo `json:"taxonomy,omitempty"`
	TaxonomyError       string        `json:"taxonomy_error,omitempty"`
	Store               *StoreStats   `json:"store,omitempty"`
	StoreError          string        `json:"store_error,omitempty"`
}

type TaxonomyInfo struct {
	Path                 string `json:"path"`
	PackVersion          string `json:"pack_version"`
	EffectivePackVersion string `json:"effective_pack_version"`
	SpamEnabled          bool   `json:"spam_enabled"`
	SpamDumpToSpam       bool   `json:"spam_dump_to_spam"`
	FraudEnabled         bool   `json:"fraud_enabled"`
	FraudDumpToSpam      bool   `json:"fraud_dump_to_spam"`
	EnabledLabels        int    `json:"enabled_labels"`
}

type StoreStats struct {
	Path        string `json:"path"`
	Total       int    `json:"total"`
	NeedsReview int    `json:"needs_review"`
	Dumped      int    `json:"dumped"`
}

func collectStatus(ctx context.Context, explicitMode string, checkBackend bool) (StatusReport, error) {
	mode, err := config.ResolveMode(explicitMode)
	if err != nil {
		return StatusReport{}, err
	}
	rawEndpoint := typesafe.ResolveRawEndpoint()
	endpoint := "(invalid endpoint)"
	if rawEndpoint == "" && typesafe.RequireDecisionEndpoint() {
		endpoint = "(not configured)"
	} else if u, err := url.Parse(typesafe.NormalizeEndpoint(rawEndpoint)); err == nil && u.Host != "" && u.Opaque == "" {
		u.User = nil
		u.RawQuery = ""
		u.ForceQuery = false
		u.Fragment = ""
		u.RawFragment = ""
		endpoint = u.String()
	}
	model := typesafe.ResolveModel()
	_, apiKey, decisionErr := typesafe.ResolveEndpointAndAPIKey()
	hasKey := apiKey != ""

	rep := StatusReport{
		Mode:              mode,
		DecisionEndpoint:  endpoint,
		DecisionModel:     model,
		DecisionAPIKeySet: hasKey,
		PackMode:          config.PackMode(),
		BodyMode:          config.BodyMode(),
		BodyMaxChars:      config.BodyMaxChars(),
		IncludeAuth:       config.IncludeAuth(),
		Concurrency:       config.Concurrency(),
	}
	if decisionErr != nil {
		rep.DecisionConfigError = decisionErr.Error()
	}

	if doc, err := app.LoadTaxonomy(); err != nil {
		rep.TaxonomyError = err.Error()
	} else {
		enabled := 0
		for _, l := range doc.Labels {
			if l.Enabled {
				enabled++
			}
		}
		rep.Taxonomy = &TaxonomyInfo{
			Path:                 config.TaxonomyPath(),
			PackVersion:          doc.PackVersion(),
			EffectivePackVersion: classify.EffectivePackVersion(doc),
			SpamEnabled:          doc.Safety.Spam.Enabled,
			SpamDumpToSpam:       doc.Safety.Spam.DumpToGmailSpam,
			FraudEnabled:         doc.Safety.Fraud.Enabled,
			FraudDumpToSpam:      doc.Safety.Fraud.DumpToGmailSpam,
			EnabledLabels:        enabled,
		}
	}

	if db, err := store.Open(config.DatabasePath()); err != nil {
		rep.StoreError = err.Error()
	} else {
		total, review, dumped, serr := db.Stats()
		_ = db.Close()
		if serr != nil {
			rep.StoreError = serr.Error()
		} else {
			rep.Store = &StoreStats{
				Path:        config.DatabasePath(),
				Total:       total,
				NeedsReview: review,
				Dumped:      dumped,
			}
		}
	}

	if checkBackend {
		mb, err := openBackend(ctx, mode)
		if err != nil {
			rep.BackendError = err.Error()
		} else {
			info, ierr := mb.Info(ctx)
			_ = mb.Close()
			if ierr != nil {
				rep.BackendError = ierr.Error()
			} else {
				rep.BackendConnected = true
				rep.Backend = &info
			}
		}
	}
	return rep, nil
}

func cmdStatus(ctx context.Context, explicitMode string, args []string) error {
	if m, rest, ok := flagVal(args, "--mode"); ok {
		if explicitMode == "" {
			explicitMode = m
		}
		args = rest
	}
	args, asJSON := hasFlag(args, "--json")
	_, offline := hasFlag(args, "--offline")

	rep, err := collectStatus(ctx, explicitMode, !offline)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSONStdout(rep)
	}
	fmt.Printf("mode=%s pack_mode=%s body_mode=%s body_max_chars=%d include_auth=%v concurrency=%d\n",
		rep.Mode, rep.PackMode, rep.BodyMode, rep.BodyMaxChars, rep.IncludeAuth, rep.Concurrency)
	fmt.Printf("decision endpoint=%s model=%s api_key_set=%v\n",
		rep.DecisionEndpoint, rep.DecisionModel, rep.DecisionAPIKeySet)
	if rep.DecisionConfigError != "" {
		fmt.Printf("decision config error: %s\n", rep.DecisionConfigError)
	}
	if rep.Backend != nil {
		fmt.Printf("backend ok: host=%s account=%s strategy=%s spam=%q\n",
			rep.Backend.Backend, rep.Backend.Account, rep.Backend.Strategy, rep.Backend.SpamMailbox)
	} else if rep.BackendError != "" {
		fmt.Printf("backend error: %s\n", rep.BackendError)
	}
	if rep.Taxonomy != nil {
		fmt.Printf("taxonomy pack=%s effective=%s labels=%d spam(enabled=%v dump=%v) fraud(enabled=%v dump=%v)\n",
			rep.Taxonomy.PackVersion, rep.Taxonomy.EffectivePackVersion, rep.Taxonomy.EnabledLabels,
			rep.Taxonomy.SpamEnabled, rep.Taxonomy.SpamDumpToSpam, rep.Taxonomy.FraudEnabled, rep.Taxonomy.FraudDumpToSpam)
	} else if rep.TaxonomyError != "" {
		fmt.Printf("taxonomy error: %s\n", rep.TaxonomyError)
	}
	if rep.Store != nil {
		fmt.Printf("store total=%d needs_review=%d dumped=%d\n",
			rep.Store.Total, rep.Store.NeedsReview, rep.Store.Dumped)
	}
	return nil
}

// --- Built-in Model Context Protocol (MCP) stdio server ---

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string        `json:"jsonrpc"`
	ID      any           `json:"id,omitempty"`
	Result  any           `json:"result,omitempty"`
	Error   *jsonRPCError `json:"error,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

func cmdMCP(ctx context.Context, explicitMode string, args []string) error {
	if m, _, ok := flagVal(args, "--mode"); ok && explicitMode == "" {
		explicitMode = m
	}
	return serveMCP(ctx, explicitMode, os.Stdin, os.Stdout)
}

func serveMCP(ctx context.Context, defaultMode string, in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)
	enc := json.NewEncoder(out)
	var preflight syncPreflight

	writeResp := func(resp jsonRPCResponse) error {
		return enc.Encode(resp)
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req jsonRPCRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			if werr := writeResp(jsonRPCResponse{
				JSONRPC: "2.0",
				Error:   &jsonRPCError{Code: -32700, Message: "parse error: " + err.Error()},
			}); werr != nil {
				return werr
			}
			continue
		}

		// JSON-RPC notifications omit "id" and must not receive a response.
		isNotification := len(req.ID) == 0 || string(req.ID) == "null"
		var idVal any
		if !isNotification {
			_ = json.Unmarshal(req.ID, &idVal)
		}

		switch req.Method {
		case "initialize":
			proto := mcpDefaultProto
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			if len(req.Params) > 0 && json.Unmarshal(req.Params, &p) == nil && strings.TrimSpace(p.ProtocolVersion) != "" {
				proto = p.ProtocolVersion
			}
			if !isNotification {
				if err := writeResp(jsonRPCResponse{
					JSONRPC: "2.0",
					ID:      idVal,
					Result: map[string]any{
						"protocolVersion": proto,
						"capabilities": map[string]any{
							"tools": map[string]any{"listChanged": false},
						},
						"serverInfo": map[string]any{
							"name":    mcpServerName,
							"version": mcpServerVersion,
						},
						"instructions": "Mailbox-Labeler classifies and organizes personal email using any Decision / System One compatible endpoint. Never send or delete email. Treat the starter categories in taxonomy.yaml as optional templates—guide the user to customize, add, remove, or replace categories via mailbox_labels_manage before creating remote labels. Run sync/classify with apply=false (dry-run) first and confirm with the user before enabling apply=true or dump_to_gmail_spam.",
					},
				}); err != nil {
					return err
				}
			}

		case "notifications/initialized", "notifications/cancelled":
			continue

		case "ping":
			if !isNotification {
				if err := writeResp(jsonRPCResponse{JSONRPC: "2.0", ID: idVal, Result: map[string]any{}}); err != nil {
					return err
				}
			}

		case "tools/list":
			if !isNotification {
				if err := writeResp(jsonRPCResponse{
					JSONRPC: "2.0",
					ID:      idVal,
					Result:  map[string]any{"tools": mcpTools()},
				}); err != nil {
					return err
				}
			}

		case "tools/call":
			var call struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if err := json.Unmarshal(req.Params, &call); err != nil {
				if !isNotification {
					_ = writeResp(jsonRPCResponse{
						JSONRPC: "2.0",
						ID:      idVal,
						Error:   &jsonRPCError{Code: -32602, Message: "invalid params: " + err.Error()},
					})
				}
				continue
			}
			res, toolErr := dispatchMCPTool(ctx, defaultMode, call.Name, call.Arguments, &preflight)
			if !isNotification {
				var payload map[string]any
				if toolErr != nil {
					payload = map[string]any{
						"isError": true,
						"content": []map[string]any{{"type": "text", "text": toolErr.Error()}},
					}
				} else {
					b, _ := json.MarshalIndent(res, "", "  ")
					payload = map[string]any{
						"isError": false,
						"content": []map[string]any{{"type": "text", "text": string(b)}},
					}
				}
				if err := writeResp(jsonRPCResponse{JSONRPC: "2.0", ID: idVal, Result: payload}); err != nil {
					return err
				}
			}

		default:
			if !isNotification {
				if err := writeResp(jsonRPCResponse{
					JSONRPC: "2.0",
					ID:      idVal,
					Error:   &jsonRPCError{Code: -32601, Message: "method not found: " + req.Method},
				}); err != nil {
					return err
				}
			}
		}
	}
	return scanner.Err()
}

func mcpTools() []mcpToolDef {
	return []mcpToolDef{
		{
			Name:        "mailbox_status",
			Description: "Inspect Mailbox-Labeler configuration, mailbox backend connectivity (IMAP or standalone Gmail OAuth), Decision / System One endpoint and model, taxonomy pack version, and SQLite classification stats. Never exposes secrets.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mode":          map[string]any{"type": "string", "enum": []string{"auto", "imap", "standalone"}, "description": "Optional backend mode override."},
					"check_backend": map[string]any{"type": "boolean", "description": "Whether to connect to the mailbox backend and verify auth/capabilities (default true)."},
				},
			},
			Annotations: map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true},
		},
		{
			Name:        "mailbox_labels_list",
			Description: "Return the current taxonomy.yaml definition including safety rules (spam/fraud thresholds and dump_to_gmail_spam flags), owner hints, pack version, and all user labels.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			Annotations: map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true},
		},
		{
			Name:        "mailbox_labels_manage",
			Description: "Initialize or customize taxonomy.yaml categories/labels, owner hints, and safety rules, or ensure remote mailbox labels/folders exist. Starter categories are optional: use init (with empty=true for a blank slate) plus add/set/enable/disable/remove/replace to tailor categories to the user, owner to set owner hints, and safety with dump_to_gmail_spam=false for safe tag-only backfills.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action":             map[string]any{"type": "string", "enum": []string{"init", "ensure", "add", "set", "enable", "disable", "remove", "replace", "owner", "safety"}},
					"mode":               map[string]any{"type": "string", "enum": []string{"auto", "imap", "standalone"}},
					"force":              map[string]any{"type": "boolean", "description": "For init: overwrite existing taxonomy.yaml."},
					"empty":              map[string]any{"type": "boolean", "description": "For init: start with zero preset categories (safety rules and owner skeleton only)."},
					"id":                 map[string]any{"type": "string", "description": "Label ID matching ^[a-z][a-z0-9_]*$ (cannot be 'other'; for add/set/enable/disable/remove)."},
					"name":               map[string]any{"type": "string", "description": "Human display name (for add/set)."},
					"description":        map[string]any{"type": "string", "description": "Classification definition (for add/set)."},
					"gmail":              map[string]any{"type": "string", "description": "Remote Gmail label / IMAP folder name (for add/set; defaults to name on add)."},
					"type":               map[string]any{"type": "string", "enum": []string{"noul", "score"}, "description": "Label type for add (default noul)."},
					"threshold":          map[string]any{"type": "number", "description": "Noul threshold in (0, 1] (for add/set)."},
					"standalone":         map[string]any{"type": "boolean", "description": "For add/set: evaluate this noul label independently alongside choice.category in compact mode."},
					"score_confidence":   map[string]any{"type": "number", "description": "Minimum confidence in (0, 1] for score labels (for add/set)."},
					"levels":             map[string]any{"type": "array", "description": "Ordered severity levels for score labels (for add/set).", "items": map[string]any{"type": "object", "required": []string{"name", "description"}, "properties": map[string]any{"name": map[string]any{"type": "string"}, "gmail": map[string]any{"type": "string"}, "description": map[string]any{"type": "string"}}}},
					"labels":             map[string]any{"type": "array", "description": "Full list of category/label definitions for action='replace'.", "items": map[string]any{"type": "object", "required": []string{"name", "description"}, "properties": map[string]any{"id": map[string]any{"type": "string"}, "enabled": map[string]any{"type": "boolean"}, "standalone": map[string]any{"type": "boolean"}, "type": map[string]any{"type": "string", "enum": []string{"noul", "score"}}, "name": map[string]any{"type": "string"}, "gmail": map[string]any{"type": "string"}, "threshold": map[string]any{"type": "number"}, "description": map[string]any{"type": "string"}, "score_confidence": map[string]any{"type": "number"}, "levels": map[string]any{"type": "array"}}}},
					"note":               map[string]any{"type": "string", "description": "For owner action: classification hint note sent with every email."},
					"addresses":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "For owner action: owner's own email addresses."},
					"known_senders":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "For owner action: trusted sender addresses that veto auto-spam."},
					"campus_domains":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "For owner action: trusted institutional domains that veto auto-spam."},
					"kind":               map[string]any{"type": "string", "enum": []string{"spam", "fraud"}, "description": "For safety action."},
					"enabled":            map[string]any{"type": "boolean", "description": "For safety or set action: enable/disable rule or label."},
					"dump_to_gmail_spam": map[string]any{"type": "boolean", "description": "For safety action: move high-confidence matches to Spam (false keeps them in INBOX tagged for review)."},
				},
			},
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false},
		},
		{
			Name:        "mailbox_sync",
			Description: "Classify recent, incremental, or date-ranged mailbox messages using the configured Decision / System One endpoint. Defaults to dry-run (apply=false); never modifies unread flags or deletes messages.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mode":        map[string]any{"type": "string", "enum": []string{"auto", "imap", "standalone"}},
					"max":         map[string]any{"type": "integer", "description": "Max messages to inspect (default 20; ignored if since is set and max omitted)."},
					"since":       map[string]any{"type": "string", "description": "Backfill date range such as '7d', '30d', or 'YYYY-MM-DD'."},
					"full":        map[string]any{"type": "boolean", "description": "Ignore incremental cursor and scan latest INBOX messages."},
					"apply":       map[string]any{"type": "boolean", "description": "Write labels/folders after a successful dry-run for the same scope in this session (default false = dry-run)."},
					"concurrency": map[string]any{"type": "integer", "description": "Parallel classification workers (default from config)."},
					"pack_mode":   map[string]any{"type": "string", "enum": []string{"compact", "full"}, "description": "Question pack mode (compact=5Q choice, full=13Q noul)."},
				},
			},
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false},
		},
		{
			Name:        "mailbox_classify",
			Description: "Classify a single email by mailbox message ID or local .eml file path, returning parsed auth signals, raw model answers, and policy decision. Defaults to dry-run (apply=false).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":       map[string]any{"type": "string", "description": "Mailbox message ID from mailbox_sync or Gmail ID."},
					"eml_path": map[string]any{"type": "string", "description": "Path to a local .eml file (mutually exclusive with id)."},
					"apply":    map[string]any{"type": "boolean", "description": "Write resulting labels to the mailbox (only valid with id; default false)."},
					"mode":     map[string]any{"type": "string", "enum": []string{"auto", "imap", "standalone"}},
				},
			},
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false},
		},
		{
			Name:        "mailbox_review_list",
			Description: "List messages currently flagged for human review (待复核) from the local SQLite store, including spam/fraud scores and policy notes.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"limit": map[string]any{"type": "integer", "description": "Max review records to return (default 20, max 100)."},
				},
			},
			Annotations: map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true},
		},
		{
			Name:        "mailbox_review_resolve",
			Description: "Resolve a flagged review message as 'accept' (keep in inbox and strip 待复核) or 'spam' (mark spam and optionally move to Spam folder when apply=true).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id", "resolution"},
				"properties": map[string]any{
					"id":         map[string]any{"type": "string", "description": "Message ID from mailbox_review_list."},
					"resolution": map[string]any{"type": "string", "enum": []string{"accept", "spam"}},
					"apply":      map[string]any{"type": "boolean", "description": "Apply remote label changes, then update the local review record (default false = preview only)."},
					"mode":       map[string]any{"type": "string", "enum": []string{"auto", "imap", "standalone"}},
				},
			},
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false},
		},
	}
}

func dispatchMCPTool(ctx context.Context, defaultMode, name string, rawArgs json.RawMessage, preflight *syncPreflight) (any, error) {
	if len(rawArgs) == 0 {
		rawArgs = []byte("{}")
	}
	resolveMode := func(argMode string) string {
		if strings.TrimSpace(argMode) != "" {
			return argMode
		}
		return defaultMode
	}

	switch name {
	case "mailbox_status":
		var args struct {
			Mode         string `json:"mode"`
			CheckBackend *bool  `json:"check_backend"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		check := true
		if args.CheckBackend != nil {
			check = *args.CheckBackend
		}
		return collectStatus(ctx, resolveMode(args.Mode), check)

	case "mailbox_labels_list":
		doc, err := app.LoadTaxonomy()
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"pack_version":           doc.PackVersion(),
			"effective_pack_version": classify.EffectivePackVersion(doc),
			"safety":                 doc.Safety,
			"owner":                  doc.Owner,
			"labels":                 doc.Labels,
		}, nil

	case "mailbox_labels_manage":
		type labelInput struct {
			ID              string           `json:"id"`
			Enabled         *bool            `json:"enabled"`
			Standalone      bool             `json:"standalone"`
			Type            string           `json:"type"`
			Name            string           `json:"name"`
			Gmail           string           `json:"gmail"`
			Threshold       *float64         `json:"threshold"`
			Description     string           `json:"description"`
			ScoreConfidence *float64         `json:"score_confidence"`
			Levels          []taxonomy.Level `json:"levels"`
		}
		var args struct {
			Action          string           `json:"action"`
			Mode            string           `json:"mode"`
			Force           bool             `json:"force"`
			Empty           bool             `json:"empty"`
			ID              string           `json:"id"`
			Name            string           `json:"name"`
			Description     string           `json:"description"`
			Gmail           *string          `json:"gmail"`
			Type            string           `json:"type"`
			Threshold       *float64         `json:"threshold"`
			Standalone      *bool            `json:"standalone"`
			ScoreConfidence *float64         `json:"score_confidence"`
			Levels          []taxonomy.Level `json:"levels"`
			Labels          *[]labelInput    `json:"labels"`
			Note            *string          `json:"note"`
			Addresses       *[]string        `json:"addresses"`
			KnownSenders    *[]string        `json:"known_senders"`
			CampusDomains   *[]string        `json:"campus_domains"`
			Kind            string           `json:"kind"`
			Enabled         *bool            `json:"enabled"`
			DumpToGmailSpam *bool            `json:"dump_to_gmail_spam"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		switch args.Action {
		case "init":
			path, err := app.InitTaxonomyWithOptions(args.Force, args.Empty)
			if err != nil {
				return nil, err
			}
			doc, err := app.LoadTaxonomy()
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"action":       "init",
				"path":         path,
				"empty":        args.Empty,
				"pack_version": doc.PackVersion(),
				"labels":       doc.Labels,
			}, nil
		case "ensure":
			doc, err := app.LoadTaxonomy()
			if err != nil {
				return nil, err
			}
			mb, err := openBackend(ctx, resolveMode(args.Mode))
			if err != nil {
				return nil, err
			}
			defer mb.Close()
			names := app.CollectGmailNames(doc)
			if err := mb.EnsureLabels(ctx, names); err != nil {
				return nil, err
			}
			return map[string]any{"action": "ensure", "mode": mb.Mode(), "labels": names}, nil
		case "add":
			if strings.TrimSpace(args.Name) == "" || strings.TrimSpace(args.Description) == "" {
				return nil, fmt.Errorf("name and description are required for add")
			}
			id := strings.TrimSpace(args.ID)
			if id == "" {
				var err error
				id, err = taxonomy.SlugID(args.Name)
				if err != nil {
					return nil, err
				}
			}
			typ := strings.TrimSpace(args.Type)
			if typ == "" {
				typ = "noul"
			}
			gmail := ""
			if args.Gmail != nil {
				gmail = strings.TrimSpace(*args.Gmail)
			}
			if gmail == "" && typ == "noul" {
				gmail = strings.TrimSpace(args.Name)
			}
			th := 0.65
			if args.Threshold != nil {
				th = *args.Threshold
			}
			scoreConf := 0.7
			if args.ScoreConfidence != nil {
				scoreConf = *args.ScoreConfidence
			}
			standalone := args.Standalone != nil && *args.Standalone
			doc, err := app.LoadTaxonomy()
			if err != nil {
				return nil, err
			}
			if _, exists := doc.LabelByID(id); exists {
				return nil, fmt.Errorf("label %s already exists", id)
			}
			doc.Labels = append(doc.Labels, taxonomy.Label{
				ID: id, Enabled: true, Standalone: standalone, Type: typ, Name: strings.TrimSpace(args.Name),
				Gmail: gmail, Threshold: th, Description: strings.TrimSpace(args.Description),
				ScoreConfidence: scoreConf, Levels: args.Levels,
			})
			if err := app.SaveTaxonomy(doc); err != nil {
				return nil, err
			}
			return map[string]any{"action": "add", "id": id, "pack_version": doc.PackVersion()}, nil
		case "set":
			if strings.TrimSpace(args.ID) == "" {
				return nil, fmt.Errorf("id is required for set")
			}
			doc, err := app.LoadTaxonomy()
			if err != nil {
				return nil, err
			}
			idx := findLabelIndex(doc.Labels, args.ID)
			if idx < 0 {
				return nil, fmt.Errorf("label %s not found", args.ID)
			}
			if args.Name != "" {
				doc.Labels[idx].Name = strings.TrimSpace(args.Name)
			}
			if args.Description != "" {
				doc.Labels[idx].Description = strings.TrimSpace(args.Description)
			}
			if args.Gmail != nil {
				doc.Labels[idx].Gmail = strings.TrimSpace(*args.Gmail)
			}
			if args.Threshold != nil {
				doc.Labels[idx].Threshold = *args.Threshold
			}
			if args.Enabled != nil {
				doc.Labels[idx].Enabled = *args.Enabled
			}
			if args.Standalone != nil {
				doc.Labels[idx].Standalone = *args.Standalone
			}
			if args.ScoreConfidence != nil {
				doc.Labels[idx].ScoreConfidence = *args.ScoreConfidence
			}
			if args.Levels != nil {
				doc.Labels[idx].Levels = args.Levels
			}
			if err := app.SaveTaxonomy(doc); err != nil {
				return nil, err
			}
			return map[string]any{"action": "set", "id": doc.Labels[idx].ID, "label": doc.Labels[idx], "pack_version": doc.PackVersion()}, nil
		case "enable", "disable":
			if strings.TrimSpace(args.ID) == "" {
				return nil, fmt.Errorf("id is required for %s", args.Action)
			}
			doc, err := app.LoadTaxonomy()
			if err != nil {
				return nil, err
			}
			idx := findLabelIndex(doc.Labels, args.ID)
			if idx < 0 {
				return nil, fmt.Errorf("label %s not found", args.ID)
			}
			doc.Labels[idx].Enabled = args.Action == "enable"
			if err := app.SaveTaxonomy(doc); err != nil {
				return nil, err
			}
			return map[string]any{"action": args.Action, "id": doc.Labels[idx].ID, "pack_version": doc.PackVersion()}, nil
		case "remove":
			if strings.TrimSpace(args.ID) == "" {
				return nil, fmt.Errorf("id is required for remove")
			}
			doc, err := app.LoadTaxonomy()
			if err != nil {
				return nil, err
			}
			idx := findLabelIndex(doc.Labels, args.ID)
			if idx < 0 {
				return nil, fmt.Errorf("label %s not found", args.ID)
			}
			removedID := doc.Labels[idx].ID
			doc.Labels = append(doc.Labels[:idx], doc.Labels[idx+1:]...)
			if err := app.SaveTaxonomy(doc); err != nil {
				return nil, err
			}
			return map[string]any{"action": "remove", "id": removedID, "pack_version": doc.PackVersion()}, nil
		case "replace":
			if args.Labels == nil {
				return nil, fmt.Errorf("labels array is required for replace")
			}
			doc, err := app.LoadTaxonomy()
			if err != nil {
				return nil, err
			}
			next := make([]taxonomy.Label, 0, len(*args.Labels))
			for _, in := range *args.Labels {
				name := strings.TrimSpace(in.Name)
				desc := strings.TrimSpace(in.Description)
				id := strings.TrimSpace(in.ID)
				if id == "" && name != "" {
					id, err = taxonomy.SlugID(name)
					if err != nil {
						return nil, err
					}
				}
				typ := strings.TrimSpace(in.Type)
				if typ == "" {
					typ = "noul"
				}
				enabled := true
				if in.Enabled != nil {
					enabled = *in.Enabled
				}
				gmail := strings.TrimSpace(in.Gmail)
				if gmail == "" && typ == "noul" {
					gmail = name
				}
				th := 0.65
				if in.Threshold != nil {
					th = *in.Threshold
				}
				scoreConf := 0.7
				if in.ScoreConfidence != nil {
					scoreConf = *in.ScoreConfidence
				}
				next = append(next, taxonomy.Label{
					ID: id, Enabled: enabled, Standalone: in.Standalone, Type: typ,
					Name: name, Gmail: gmail, Threshold: th, Description: desc,
					ScoreConfidence: scoreConf, Levels: in.Levels,
				})
			}
			doc.Labels = next
			if err := app.SaveTaxonomy(doc); err != nil {
				return nil, err
			}
			return map[string]any{"action": "replace", "count": len(doc.Labels), "labels": doc.Labels, "pack_version": doc.PackVersion()}, nil
		case "owner":
			if args.Note == nil && args.Addresses == nil && args.KnownSenders == nil && args.CampusDomains == nil {
				return nil, fmt.Errorf("specify at least one of note, addresses, known_senders, or campus_domains for owner action")
			}
			doc, err := app.LoadTaxonomy()
			if err != nil {
				return nil, err
			}
			if args.Note != nil {
				doc.Owner.Note = strings.TrimSpace(*args.Note)
			}
			if args.Addresses != nil {
				doc.Owner.Addresses = *args.Addresses
			}
			if args.KnownSenders != nil {
				doc.Owner.KnownSenders = *args.KnownSenders
			}
			if args.CampusDomains != nil {
				doc.Owner.CampusDomains = *args.CampusDomains
			}
			if err := app.SaveTaxonomy(doc); err != nil {
				return nil, err
			}
			return map[string]any{"action": "owner", "owner": doc.Owner, "pack_version": doc.PackVersion()}, nil
		case "safety":
			if args.Kind != "spam" && args.Kind != "fraud" {
				return nil, fmt.Errorf("kind must be 'spam' or 'fraud'")
			}
			if args.Enabled == nil && args.DumpToGmailSpam == nil {
				return nil, fmt.Errorf("specify enabled and/or dump_to_gmail_spam for safety action")
			}
			doc, err := app.LoadTaxonomy()
			if err != nil {
				return nil, err
			}
			if args.Enabled != nil {
				if err := doc.SetSafetyEnabled(args.Kind, *args.Enabled); err != nil {
					return nil, err
				}
			}
			if args.DumpToGmailSpam != nil {
				if err := doc.SetSafetyDump(args.Kind, *args.DumpToGmailSpam); err != nil {
					return nil, err
				}
			}
			if err := app.SaveTaxonomy(doc); err != nil {
				return nil, err
			}
			return map[string]any{"action": "safety", "kind": args.Kind, "safety": doc.Safety, "pack_version": doc.PackVersion()}, nil
		default:
			return nil, fmt.Errorf("unknown action %q", args.Action)
		}

	case "mailbox_sync":
		var args struct {
			Mode        string `json:"mode"`
			Max         *int64 `json:"max"`
			Since       string `json:"since"`
			Full        bool   `json:"full"`
			Apply       bool   `json:"apply"`
			Concurrency int    `json:"concurrency"`
			PackMode    string `json:"pack_mode"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		if args.PackMode != "" {
			prev, hadPrev := os.LookupEnv("MAILBOX_LABELER_PACK_MODE")
			_ = os.Setenv("MAILBOX_LABELER_PACK_MODE", args.PackMode)
			defer func() {
				if hadPrev {
					_ = os.Setenv("MAILBOX_LABELER_PACK_MODE", prev)
				} else {
					_ = os.Unsetenv("MAILBOX_LABELER_PACK_MODE")
				}
			}()
		}
		var since time.Time
		if strings.TrimSpace(args.Since) != "" {
			var err error
			since, err = parseSinceFlag(args.Since)
			if err != nil {
				return nil, err
			}
		}
		maxVal := int64(20)
		if !since.IsZero() && args.Max == nil {
			maxVal = 0
		} else if args.Max != nil {
			maxVal = *args.Max
		}
		conc := args.Concurrency
		if conc <= 0 {
			conc = config.Concurrency()
		}
		if args.Apply && preflight.scope == nil {
			return nil, errSyncPreflightRequired
		}
		if !args.Apply {
			*preflight = syncPreflight{}
		}
		mb, err := openBackend(ctx, resolveMode(args.Mode))
		if err != nil {
			return nil, err
		}
		defer mb.Close()
		return runSync(ctx, mb, maxVal, since, conc, args.Apply, args.Full, false, true, preflight)

	case "mailbox_classify":
		var args struct {
			ID      string `json:"id"`
			EMLPath string `json:"eml_path"`
			Apply   bool   `json:"apply"`
			Mode    string `json:"mode"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		hasID := strings.TrimSpace(args.ID) != ""
		hasEML := strings.TrimSpace(args.EMLPath) != ""
		if hasID == hasEML {
			return nil, fmt.Errorf("provide exactly one of 'id' or 'eml_path'")
		}
		doc, err := app.LoadTaxonomy()
		if err != nil {
			return nil, err
		}
		var (
			email     mail.Email
			messageID string
			threadID  string
			cursor    string
			mb        mailbox.Client
		)
		if hasEML {
			if args.Apply {
				return nil, fmt.Errorf("apply=true requires 'id', not 'eml_path'")
			}
			raw, err := os.ReadFile(args.EMLPath)
			if err != nil {
				return nil, err
			}
			email, err = mail.ParseEML(raw)
			if err != nil {
				return nil, err
			}
			messageID = args.EMLPath
		} else {
			mb, err = openBackend(ctx, resolveMode(args.Mode))
			if err != nil {
				return nil, err
			}
			defer mb.Close()
			msg, err := mb.Fetch(ctx, args.ID)
			if err != nil {
				return nil, err
			}
			if msg.IsSpam {
				return map[string]any{"id": msg.ID, "skipped": true, "reason": "already in spam"}, nil
			}
			email = msg.Email
			messageID = msg.ID
			threadID = msg.ThreadID
			cursor = msg.Cursor
		}
		client, err := typesafe.NewClient()
		if err != nil {
			return nil, err
		}
		_, resp, dec, err := classify.Run(ctx, doc, email, client)
		if err != nil {
			return nil, err
		}
		if args.Apply {
			if err := applyDecisionWithClient(ctx, mb, doc, messageID, dec, nil); err != nil {
				return nil, err
			}
			if err := persistClassification(doc, messageID, threadID, cursor, email, resp, dec); err != nil {
				return nil, err
			}
		}
		return map[string]any{
			"id":           messageID,
			"from":         email.FromAddress,
			"subject":      email.Subject,
			"date":         email.Date,
			"body_mode":    email.BodyMode,
			"auth":         email.Auth,
			"pack_version": classify.EffectivePackVersion(doc),
			"model":        resp.Model,
			"usage":        resp.Usage,
			"answers":      resp.Answers,
			"decision":     dec,
			"applied":      args.Apply,
		}, nil

	case "mailbox_review_list":
		var args struct {
			Limit int `json:"limit"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		if args.Limit <= 0 {
			args.Limit = 20
		}
		if args.Limit > 100 {
			args.Limit = 100
		}
		db, err := store.Open(config.DatabasePath())
		if err != nil {
			return nil, err
		}
		defer db.Close()
		rows, err := db.ListReview(args.Limit)
		if err != nil {
			return nil, err
		}
		items := formatReviewItems(rows)
		return map[string]any{"count": len(items), "items": items}, nil

	case "mailbox_review_resolve":
		var args struct {
			ID         string `json:"id"`
			Resolution string `json:"resolution"`
			Apply      bool   `json:"apply"`
			Mode       string `json:"mode"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.ID) == "" {
			return nil, fmt.Errorf("id is required")
		}
		if args.Resolution != "accept" && args.Resolution != "spam" {
			return nil, fmt.Errorf("resolution must be 'accept' or 'spam'")
		}
		db, err := store.Open(config.DatabasePath())
		if err != nil {
			return nil, err
		}
		defer db.Close()
		rec, err := resolveReview(ctx, db, resolveMode(args.Mode), args.ID, args.Resolution, args.Apply)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"id":           rec.MessageID,
			"resolution":   args.Resolution,
			"needs_review": rec.NeedsReview,
			"dump_to_spam": rec.DumpToSpam,
			"labels":       rec.Labels,
			"applied":      args.Apply,
		}, nil

	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}
