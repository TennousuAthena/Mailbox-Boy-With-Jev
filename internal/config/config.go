package config

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	AppName         = "mailboxboy"
	TaxonomyFile    = "taxonomy.yaml"
	CredentialsFile = "credentials.json"
	TokenFile       = "token.json"
	DatabaseFile    = "mailbox.db"
	ReviewLabel   = "待复核"
	SecurityLabel = "安全"
	MaxUserLabels   = 40
)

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
