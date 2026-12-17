package usecase

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdminPasswordServiceSetVerifyPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin-password")
	store := NewAdminPasswordService(path)
	if store.HasPassword() {
		t.Fatal("fresh store should not have a password")
	}
	if store.Verify("anything") {
		t.Fatal("fresh store must not verify any password")
	}
	if err := store.Set("correct-horse-battery"); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	if !store.HasPassword() {
		t.Fatal("store should have a password after Set")
	}
	if !store.Verify("correct-horse-battery") {
		t.Fatal("Verify() rejected the configured password")
	}
	if store.Verify("wrong-password") {
		t.Fatal("Verify() accepted the wrong password")
	}

	reloaded := NewAdminPasswordService(path)
	if !reloaded.HasPassword() || !reloaded.Verify("correct-horse-battery") {
		t.Fatal("password was not persisted across service instances")
	}
}

func TestAdminPasswordServiceUsesPBKDF2AndReadsLegacyRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin-password")
	store := NewAdminPasswordService(path)
	if err := store.Set("correct-horse-battery"); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read admin password: %v", err)
	}
	if !strings.HasPrefix(string(raw), adminPasswordAlgorithmPBKDF2+"$") {
		t.Fatalf("record = %q, want %s prefix", string(raw), adminPasswordAlgorithmPBKDF2)
	}

	const iterations = 1000
	salt := []byte("0123456789abcdef")
	hash := deriveLegacyAdminPassword([]byte("legacy-password"), salt, iterations)
	legacyPath := filepath.Join(t.TempDir(), "admin-password")
	line := fmt.Sprintf("%s$%d$%s$%s\n", adminPasswordAlgorithmLegacy, iterations,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(hash))
	if err := os.WriteFile(legacyPath, []byte(line), 0o600); err != nil {
		t.Fatalf("write legacy admin password: %v", err)
	}
	legacy := NewAdminPasswordService(legacyPath)
	if !legacy.HasPassword() || !legacy.Verify("legacy-password") || legacy.Verify("wrong-password") {
		t.Fatal("legacy admin password record should remain readable")
	}
}
