package usecase

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

const (
	adminPasswordIterations      = 120000
	adminPasswordAlgorithmPBKDF2 = "pbkdf2-sha256"
	// adminPasswordAlgorithmLegacy is the original iterated-SHA-256 format.
	// It remains readable so existing local admin password files keep working.
	adminPasswordAlgorithmLegacy = "sha256"
)

var errAdminPasswordUnset = errors.New("admin password is not configured")

type adminPasswordRecord struct {
	algorithm  string
	iterations int
	salt       []byte
	hash       []byte
}

func (r *adminPasswordRecord) verify(password string) bool {
	candidate := deriveAdminPassword(r.algorithm, password, r.salt, r.iterations)
	if len(candidate) != len(r.hash) {
		return false
	}
	return subtle.ConstantTimeCompare(candidate, r.hash) == 1
}

// AdminPasswordService persists a salted hash of the first-run admin password
// on local disk (0600) so the operator only sets it once through the web UI.
// The parsed record is cached in memory so authentication requests do not hit
// the filesystem on every call.
type AdminPasswordService struct {
	path string

	mu     sync.RWMutex
	loaded bool
	record *adminPasswordRecord
}

func NewAdminPasswordService(path string) *AdminPasswordService {
	return &AdminPasswordService{path: path}
}

func (s *AdminPasswordService) HasPassword() bool {
	_, err := s.load()
	return err == nil
}

func (s *AdminPasswordService) Verify(password string) bool {
	record, err := s.load()
	if err != nil {
		return false
	}
	return record.verify(password)
}

func (s *AdminPasswordService) Set(password string) error {
	if s == nil || s.path == "" {
		return fmt.Errorf("admin password storage is not configured")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return fmt.Errorf("generate admin password salt: %w", err)
	}
	hash, err := pbkdf2.Key(sha256.New, password, salt, adminPasswordIterations, sha256.Size)
	if err != nil {
		return fmt.Errorf("derive admin password: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create admin password directory: %w", err)
	}
	line := fmt.Sprintf("%s$%d$%s$%s\n", adminPasswordAlgorithmPBKDF2, adminPasswordIterations,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(hash))
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(line), 0o600); err != nil {
		return fmt.Errorf("write admin password: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("save admin password: %w", err)
	}
	s.mu.Lock()
	s.loaded = true
	s.record = &adminPasswordRecord{
		algorithm:  adminPasswordAlgorithmPBKDF2,
		iterations: adminPasswordIterations,
		salt:       salt,
		hash:       hash,
	}
	s.mu.Unlock()
	return nil
}

func (s *AdminPasswordService) load() (*adminPasswordRecord, error) {
	if s == nil || s.path == "" {
		return nil, fmt.Errorf("admin password storage is not configured")
	}
	s.mu.RLock()
	if s.loaded {
		record := s.record
		s.mu.RUnlock()
		if record == nil {
			return nil, errAdminPasswordUnset
		}
		return record, nil
	}
	s.mu.RUnlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loaded {
		if s.record == nil {
			return nil, errAdminPasswordUnset
		}
		return s.record, nil
	}
	record, err := readAdminPasswordFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Cache the unset state too; Set() refreshes this cache after
			// writing the first password.
			s.loaded = true
			s.record = nil
			return nil, errAdminPasswordUnset
		}
		return nil, err
	}
	s.loaded = true
	s.record = record
	return record, nil
}

func readAdminPasswordFile(path string) (*adminPasswordRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(strings.TrimSpace(string(raw)), "$")
	if len(parts) != 4 {
		return nil, fmt.Errorf("invalid admin password record")
	}
	algorithm := parts[0]
	if algorithm != adminPasswordAlgorithmPBKDF2 && algorithm != adminPasswordAlgorithmLegacy {
		return nil, fmt.Errorf("invalid admin password algorithm")
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < 1 {
		return nil, fmt.Errorf("invalid admin password iterations")
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("decode admin password salt: %w", err)
	}
	hash, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(hash) != sha256.Size {
		return nil, fmt.Errorf("decode admin password hash")
	}
	return &adminPasswordRecord{
		algorithm:  algorithm,
		iterations: iterations,
		salt:       salt,
		hash:       hash,
	}, nil
}

func deriveAdminPassword(algorithm, password string, salt []byte, iterations int) []byte {
	if algorithm == adminPasswordAlgorithmLegacy {
		return deriveLegacyAdminPassword([]byte(password), salt, iterations)
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	if err != nil {
		return nil
	}
	return key
}

// deriveLegacyAdminPassword keeps the original iterated SHA-256 derivation
// readable. It reuses one scratch buffer instead of allocating per iteration.
func deriveLegacyAdminPassword(password, salt []byte, iterations int) []byte {
	initial := make([]byte, 0, len(salt)+len(password))
	initial = append(initial, salt...)
	initial = append(initial, password...)
	sum := sha256.Sum256(initial)
	buf := make([]byte, sha256.Size+len(salt))
	for i := 0; i < iterations; i++ {
		copy(buf, sum[:])
		copy(buf[sha256.Size:], salt)
		sum = sha256.Sum256(buf)
	}
	return sum[:]
}
