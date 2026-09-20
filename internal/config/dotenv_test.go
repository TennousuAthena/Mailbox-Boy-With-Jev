package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDotEnvRawKey(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TYPESAFE_API_KEY", "")
	_ = os.Unsetenv("TYPESAFE_API_KEY")
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("apikey_test_value_not_real\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	LoadDotEnv()
	if os.Getenv("TYPESAFE_API_KEY") != "apikey_test_value_not_real" {
		t.Fatalf("got %q", os.Getenv("TYPESAFE_API_KEY"))
	}
}

func TestLoadDotEnvDoesNotOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TYPESAFE_API_KEY", "already")
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("TYPESAFE_API_KEY=fromfile\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	LoadDotEnv()
	if os.Getenv("TYPESAFE_API_KEY") != "already" {
		t.Fatalf("overwrote env")
	}
}
