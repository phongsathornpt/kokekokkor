package usecase

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const adminPasswordIterations = 120000

// AdminPasswordService persists a salted, iterated SHA-256 hash of the
// first-run admin password on local disk (0600) so the operator only sets it
// once through the web UI.
type AdminPasswordService struct {
	path string
}

func NewAdminPasswordService(path string) *AdminPasswordService {
	return &AdminPasswordService{path: path}
}

func (s *AdminPasswordService) HasPassword() bool {
	_, _, _, err := s.load()
	return err == nil
}

func (s *AdminPasswordService) Verify(password string) bool {
	salt, hash, iterations, err := s.load()
	if err != nil {
		return false
	}
	candidate := deriveAdminPassword([]byte(password), salt, iterations)
	return subtle.ConstantTimeCompare(candidate, hash) == 1
}

func (s *AdminPasswordService) Set(password string) error {
	if s == nil || s.path == "" {
		return fmt.Errorf("admin password storage is not configured")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return fmt.Errorf("generate admin password salt: %w", err)
	}
	hash := deriveAdminPassword([]byte(password), salt, adminPasswordIterations)
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create admin password directory: %w", err)
	}
	line := fmt.Sprintf("sha256$%d$%s$%s\n", adminPasswordIterations, base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(hash))
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(line), 0o600); err != nil {
		return fmt.Errorf("write admin password: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("save admin password: %w", err)
	}
	return nil
}

func (s *AdminPasswordService) load() (salt, hash []byte, iterations int, err error) {
	if s == nil || s.path == "" {
		return nil, nil, 0, fmt.Errorf("admin password storage is not configured")
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return nil, nil, 0, err
	}
	parts := strings.Split(strings.TrimSpace(string(raw)), "$")
	if len(parts) != 4 || parts[0] != "sha256" {
		return nil, nil, 0, fmt.Errorf("invalid admin password record")
	}
	iterations, err = strconv.Atoi(parts[1])
	if err != nil || iterations < 1 {
		return nil, nil, 0, fmt.Errorf("invalid admin password iterations")
	}
	salt, err = base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, nil, 0, fmt.Errorf("decode admin password salt: %w", err)
	}
	hash, err = base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(hash) != sha256.Size {
		return nil, nil, 0, fmt.Errorf("decode admin password hash")
	}
	return salt, hash, iterations, nil
}

func deriveAdminPassword(password, salt []byte, iterations int) []byte {
	sum := sha256.Sum256(append(append([]byte{}, salt...), password...))
	for i := 0; i < iterations; i++ {
		input := make([]byte, 0, len(sum)+len(salt))
		input = append(input, sum[:]...)
		input = append(input, salt...)
		sum = sha256.Sum256(input)
	}
	return sum[:]
}
