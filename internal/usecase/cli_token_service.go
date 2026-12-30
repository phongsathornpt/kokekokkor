package usecase

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// CLITokenHeader carries the HMAC-derived token for loopback `tui --attach` requests.
	CLITokenHeader = "X-Kokekokkor-CLI-Token"
	cliTokenDomain = "kokekokkor-cli-v1"
	cliSecretBytes = 32
)

// DeriveCLIToken derives the wire token from the stored hex secret so the raw
// secret file never leaves disk.
func DeriveCLIToken(secret string) string {
	mac := hmac.New(sha256.New, []byte(strings.TrimSpace(secret)))
	_, _ = mac.Write([]byte(cliTokenDomain))
	return hex.EncodeToString(mac.Sum(nil))
}

// ReadCLIToken reads <dataDir>/auth/cli-secret and returns its derived header token.
func ReadCLIToken(dataDir string) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", fmt.Errorf("data directory is required to read CLI secret")
	}
	raw, err := os.ReadFile(CLISecretPath(dataDir))
	if err != nil {
		return "", fmt.Errorf("read CLI secret: %w", err)
	}
	secret := strings.TrimSpace(string(raw))
	if secret == "" {
		return "", fmt.Errorf("CLI secret file is empty")
	}
	return DeriveCLIToken(secret), nil
}

// CLISecretPath returns the canonical path for the loopback CLI secret file.
func CLISecretPath(dataDir string) string {
	return filepath.Join(dataDir, "auth", "cli-secret")
}

// CLITokenService owns the persistent local CLI secret (<dataDir>/auth/cli-secret,
// mode 0600) used to authenticate loopback `kokekokkor tui --attach` clients
// without exposing the admin password.
type CLITokenService struct {
	path  string
	mu    sync.RWMutex
	token string
}

func NewCLITokenService(dataDir string) *CLITokenService {
	if strings.TrimSpace(dataDir) == "" {
		return nil
	}
	return &CLITokenService{path: CLISecretPath(dataDir)}
}

// EnsureToken loads the existing secret or creates a new 256-bit secret with
// mode 0600 atomically, returning the derived wire token.
func (s *CLITokenService) EnsureToken() (string, error) {
	if s == nil || s.path == "" {
		return "", fmt.Errorf("CLI token service is not configured")
	}
	s.mu.RLock()
	if s.token != "" {
		tok := s.token
		s.mu.RUnlock()
		return tok, nil
	}
	s.mu.RUnlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" {
		return s.token, nil
	}
	if raw, err := os.ReadFile(s.path); err == nil {
		if secret := strings.TrimSpace(string(raw)); secret != "" {
			s.token = DeriveCLIToken(secret)
			return s.token, nil
		}
	}
	buf := make([]byte, cliSecretBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate CLI secret: %w", err)
	}
	secret := hex.EncodeToString(buf)
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return "", fmt.Errorf("create CLI auth dir: %w", err)
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(secret+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write CLI secret: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("save CLI secret: %w", err)
	}
	s.token = DeriveCLIToken(secret)
	return s.token, nil
}

// Verify compares candidate against the active derived CLI token in constant time.
func (s *CLITokenService) Verify(candidate string) bool {
	if s == nil || candidate == "" {
		return false
	}
	tok, err := s.EnsureToken()
	if err != nil || len(candidate) != len(tok) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(tok)) == 1
}
