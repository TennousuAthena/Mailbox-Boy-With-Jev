package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	AppName         = "mailboxboy"
	TaxonomyFile    = "taxonomy.yaml"
	CredentialsFile = "credentials.json"
	TokenFile       = "token.json"
	DatabaseFile    = "mailbox.db"
	ReviewLabel     = "待复核"
	SecurityLabel   = "安全"
	MaxUserLabels   = 40

	ModeStandalone = "standalone"
	ModeIMAP       = "imap"
	ModeAuto       = "auto"

	BodyModeRendered = "rendered"
	BodyModeText     = "text"
	BodyModeRawHTML  = "raw_html"

	PackModeCompact = "compact"
	PackModeFull    = "full"
)

// PackMode returns the question-pack strategy:
// "compact" (default: 5 questions using a single `choice` pass for life categories, ~4x faster on Instant models)
// or "full" (13 independent `noul`/`score` questions with full state.taxonomy).
func PackMode() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MAILBOXBOY_PACK_MODE"))) {
	case PackModeFull, "noul":
		return PackModeFull
	default:
		return PackModeCompact
	}
}

// Concurrency returns the number of parallel classification workers in sync (default 8).
func Concurrency() int {
	raw := strings.TrimSpace(os.Getenv("MAILBOXBOY_CONCURRENCY"))
	if raw == "" {
		return 8
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 8
	}
	if n > 32 {
		return 32
	}
	return n
}

// BodyMode returns the configured email body rendering mode:
// "rendered" (default, HTML DOM rendered to clean text), "text" (plain-first), or "raw_html".
func BodyMode() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MAILBOXBOY_BODY_MODE"))) {
	case BodyModeText, "plain":
		return BodyModeText
	case BodyModeRawHTML, "html", "raw-html":
		return BodyModeRawHTML
	default:
		return BodyModeRendered
	}
}

// BodyMaxChars returns the character budget for email body_text (default 3000, max 12000).
func BodyMaxChars() int {
	raw := strings.TrimSpace(os.Getenv("MAILBOXBOY_BODY_MAX_CHARS"))
	if raw == "" {
		return 3000
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 3000
	}
	if n > 12000 {
		return 12000
	}
	return n
}

// IncludeAuth reports whether parsed email authentication / relay / link-domain
// signals should be included in state.email.auth (default true).
func IncludeAuth() bool {
	raw := strings.TrimSpace(os.Getenv("MAILBOXBOY_INCLUDE_AUTH"))
	if raw == "" {
		return true
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return true
	}
	return v
}

type IMAPConfig struct {
	Host        string
	User        string
	Pass        string
	TLSMode     string // tls (default), starttls, insecure
	Inbox       string // default INBOX
	SpamMailbox string // optional; auto-discovered via \Junk when empty
	LabelMode   string // auto (default), copy, move
	LabelPrefix string // optional folder prefix (e.g. "Labels/" or "MailboxBoy/")
	Idle        bool   // default true in serve
}

// ResolveMode determines the active mailbox backend mode ("standalone" or "imap").
// Precedence: explicit flag > MAILBOXBOY_MODE env > auto-detection (imap if IMAP_HOST or IMAP_USER is set, else standalone).
func ResolveMode(explicit string) (string, error) {
	raw := strings.ToLower(strings.TrimSpace(explicit))
	if raw == "" {
		raw = strings.ToLower(strings.TrimSpace(os.Getenv("MAILBOXBOY_MODE")))
	}
	switch raw {
	case "", ModeAuto:
		if strings.TrimSpace(os.Getenv("IMAP_HOST")) != "" || strings.TrimSpace(os.Getenv("IMAP_USER")) != "" {
			return ModeIMAP, nil
		}
		return ModeStandalone, nil
	case ModeStandalone, "gmail", "oauth", "gmail-api":
		return ModeStandalone, nil
	case ModeIMAP:
		return ModeIMAP, nil
	default:
		return "", fmt.Errorf("invalid mode %q (want %q, %q, or %q)", raw, ModeStandalone, ModeIMAP, ModeAuto)
	}
}

func LoadIMAPConfig() IMAPConfig {
	tlsMode := strings.ToLower(EnvOr("IMAP_TLS", "tls"))
	host := NormalizeIMAPAddr(strings.TrimSpace(os.Getenv("IMAP_HOST")), tlsMode)
	pass := os.Getenv("IMAP_PASS")
	if pass == "" {
		pass = os.Getenv("IMAP_PASSWORD")
	}
	idle := true
	if raw := strings.TrimSpace(os.Getenv("IMAP_IDLE")); raw != "" {
		if v, err := strconv.ParseBool(raw); err == nil {
			idle = v
		}
	}
	return IMAPConfig{
		Host:        host,
		User:        strings.TrimSpace(os.Getenv("IMAP_USER")),
		Pass:        pass,
		TLSMode:     tlsMode,
		Inbox:       EnvOr("IMAP_INBOX", "INBOX"),
		SpamMailbox: strings.TrimSpace(os.Getenv("IMAP_SPAM_MAILBOX")),
		LabelMode:   strings.ToLower(EnvOr("IMAP_LABEL_MODE", "auto")),
		LabelPrefix: strings.TrimSpace(os.Getenv("IMAP_LABEL_PREFIX")),
		Idle:        idle,
	}
}

func NormalizeIMAPAddr(host, tlsMode string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host
	}
	port := "993"
	if tlsMode == "starttls" || tlsMode == "insecure" {
		port = "143"
	}
	return net.JoinHostPort(strings.Trim(host, "[]"), port)
}

func (c IMAPConfig) Validate() error {
	if strings.TrimSpace(c.Host) == "" {
		return fmt.Errorf("IMAP_HOST is required in imap mode (e.g. imap.gmail.com:993)")
	}
	if strings.TrimSpace(c.User) == "" {
		return fmt.Errorf("IMAP_USER is required in imap mode")
	}
	if c.Pass == "" {
		return fmt.Errorf("IMAP_PASS is required in imap mode (use an App Password / 授权码)")
	}
	switch c.TLSMode {
	case "tls", "starttls", "insecure":
	default:
		return fmt.Errorf("invalid IMAP_TLS %q (want tls, starttls, or insecure)", c.TLSMode)
	}
	switch c.LabelMode {
	case "auto", "copy", "move":
	default:
		return fmt.Errorf("invalid IMAP_LABEL_MODE %q (want auto, copy, or move)", c.LabelMode)
	}
	return nil
}

func ConfigDir() string {
	if dir := os.Getenv("MAILBOXBOY_CONFIG_DIR"); dir != "" {
		return dir
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, AppName)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return AppName
	}
	return filepath.Join(home, ".config", AppName)
}

func DataDir() string {
	if dir := os.Getenv("MAILBOXBOY_DATA_DIR"); dir != "" {
		return dir
	}
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, AppName)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return AppName
	}
	return filepath.Join(home, ".local", "share", AppName)
}

func TaxonomyPath() string    { return filepath.Join(ConfigDir(), TaxonomyFile) }
func CredentialsPath() string { return filepath.Join(ConfigDir(), CredentialsFile) }
func TokenPath() string       { return filepath.Join(ConfigDir(), TokenFile) }
func DatabasePath() string    { return filepath.Join(DataDir(), DatabaseFile) }

func EnsureDirs() error {
	if err := os.MkdirAll(ConfigDir(), 0o700); err != nil {
		return err
	}
	return os.MkdirAll(DataDir(), 0o700)
}

func EnvOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func EnvDuration(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return fallback
	}
	return d
}
