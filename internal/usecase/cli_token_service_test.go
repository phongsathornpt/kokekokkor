package usecase

import (
	"os"
	"testing"
)

func TestCLITokenServiceCreateReadVerify(t *testing.T) {
	dir := t.TempDir()
	svc := NewCLITokenService(dir)
	tok1, err := svc.EnsureToken()
	if err != nil {
		t.Fatalf("EnsureToken: %v", err)
	}
	if len(tok1) != 64 {
		t.Fatalf("expected 64 hex chars, got %d", len(tok1))
	}

	info, err := os.Stat(CLISecretPath(dir))
	if err != nil {
		t.Fatalf("stat cli-secret: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("cli-secret perms = %o, want 0600", info.Mode().Perm())
	}

	readTok, err := ReadCLIToken(dir)
	if err != nil {
		t.Fatalf("ReadCLIToken: %v", err)
	}
	if readTok != tok1 {
		t.Fatalf("ReadCLIToken = %q, want %q", readTok, tok1)
	}
	if !svc.Verify(readTok) {
		t.Fatal("expected Verify to accept derived token")
	}
	if svc.Verify("wrong-token") || svc.Verify("") {
		t.Fatal("expected Verify to reject invalid tokens")
	}

	// Reloading from disk returns the same derived token.
	svc2 := NewCLITokenService(dir)
	tok2, err := svc2.EnsureToken()
	if err != nil || tok2 != tok1 {
		t.Fatalf("reload token = (%q, %v), want %q", tok2, err, tok1)
	}
}
