package config

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// LoadDotEnv reads KEY=VALUE files without overwriting variables already in the
// environment. It looks at .env in the current directory, parent dirs, and the
// config directory. A lone line starting with apikey_ or sk- is treated as
// TYPESAFE_API_KEY so a pasted raw key still works.
func LoadDotEnv() {
	seen := map[string]struct{}{}
	for _, path := range dotenvCandidates() {
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		applyDotEnvFile(path)
	}
}

func dotenvCandidates() []string {
	var out []string
	if wd, err := os.Getwd(); err == nil {
		dir := wd
		for i := 0; i < 6; i++ {
			out = append(out, filepath.Join(dir, ".env"))
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	out = append(out, filepath.Join(ConfigDir(), ".env"))
	return out
}

func applyDotEnvFile(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			if strings.HasPrefix(line, "apikey_") || strings.HasPrefix(line, "sk-") {
				setIfEmpty("TYPESAFE_API_KEY", line)
			}
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.Trim(strings.TrimSpace(val), `"'`)
		if key != "" {
			setIfEmpty(key, val)
		}
	}
}

func setIfEmpty(key, val string) {
	if strings.TrimSpace(os.Getenv(key)) == "" {
		_ = os.Setenv(key, val)
	}
}
