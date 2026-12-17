package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultDataDir returns the directory used for local SQLite state, the
// auto-generated credential encryption key, and the first-run admin password.
// KOKEKOKKOR_DATA_DIR overrides the default ~/.kokekokkor location.
func DefaultDataDir() (string, error) {
	if raw := strings.TrimSpace(os.Getenv("KOKEKOKKOR_DATA_DIR")); raw != "" {
		return raw, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".kokekokkor"), nil
}

// EnsureDataDir creates the data directory (0700) and returns it.
func EnsureDataDir() (string, error) {
	dir, err := DefaultDataDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create data directory %q: %w", dir, err)
	}
	return dir, nil
}
