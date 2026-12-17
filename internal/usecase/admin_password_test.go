package usecase

import (
	"path/filepath"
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
