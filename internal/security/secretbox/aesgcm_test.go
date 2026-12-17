package secretbox

import (
	"bytes"
	"strings"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/domain/credential"
)

func testKey(seed byte) []byte {
	key := make([]byte, 32)
	for i := range key {
		key[i] = seed + byte(i)
	}
	return key
}

func newTestKeyring(t *testing.T) *Keyring {
	t.Helper()
	ring, err := NewKeyring("v1", map[string][]byte{"v1": testKey(1)})
	if err != nil {
		t.Fatalf("NewKeyring: %v", err)
	}
	return ring
}

func ref(providerID string, kind credential.Kind) credential.Ref {
	return credential.Ref{ProviderID: providerID, Kind: kind}
}

func TestSealOpenRoundTrip(t *testing.T) {
	ring := newTestKeyring(t)
	secret := ref("openai-main", credential.KindAPIKey)
	plaintext := []byte("sk-live-abcdef0123456789")

	encrypted, err := ring.Seal(secret, plaintext)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if encrypted.KeyVersion != "v1" {
		t.Errorf("KeyVersion = %q, want v1", encrypted.KeyVersion)
	}
	if len(encrypted.Nonce) == 0 {
		t.Error("Nonce is empty")
	}
	if bytes.Contains(encrypted.Ciphertext, plaintext) {
		t.Error("ciphertext contains plaintext")
	}

	got, err := ring.Open(secret, encrypted)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Errorf("Open = %q, want %q", got, plaintext)
	}
}

func TestSealEmptyPlaintextRoundTrip(t *testing.T) {
	ring := newTestKeyring(t)
	secret := ref("anthropic-main", credential.KindOAuthAccessToken)
	encrypted, err := ring.Seal(secret, nil)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	got, err := ring.Open(secret, encrypted)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("Open = %q, want empty", got)
	}
}

func TestAADBindsProviderAndKind(t *testing.T) {
	ring := newTestKeyring(t)
	cases := []struct {
		name      string
		sealed    credential.Ref
		opened    credential.Ref
		wantError bool
	}{
		{
			name:   "same ref",
			sealed: ref("openai-main", credential.KindAPIKey),
			opened: ref("openai-main", credential.KindAPIKey),
		},
		{
			name:      "different provider",
			sealed:    ref("openai-main", credential.KindAPIKey),
			opened:    ref("openai-spare", credential.KindAPIKey),
			wantError: true,
		},
		{
			name:      "different kind",
			sealed:    ref("openai-main", credential.KindAPIKey),
			opened:    ref("openai-main", credential.KindOAuthAccessToken),
			wantError: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			encrypted, err := ring.Seal(tc.sealed, []byte("supersecret"))
			if err != nil {
				t.Fatalf("Seal: %v", err)
			}
			_, err = ring.Open(tc.opened, encrypted)
			if tc.wantError {
				if err == nil {
					t.Fatal("Open succeeded, want authentication failure")
				}
				if !strings.Contains(err.Error(), "decrypt credential") {
					t.Errorf("error = %v, want decrypt credential wrapper", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
		})
	}
}

func TestSealRejectsInvalidRef(t *testing.T) {
	ring := newTestKeyring(t)
	if _, err := ring.Seal(credential.Ref{}, []byte("x")); err == nil {
		t.Fatal("Seal accepted an empty ref")
	}
	if _, err := ring.Open(credential.Ref{ProviderID: "openai-main"}, credential.Envelope{KeyVersion: "v1"}); err == nil {
		t.Fatal("Open accepted a ref with empty kind")
	}
}

func TestSealUsesFreshNonce(t *testing.T) {
	ring := newTestKeyring(t)
	secret := ref("gemini-main", credential.KindAPIKey)
	seen := make(map[string]struct{}, 64)
	for i := 0; i < 64; i++ {
		encrypted, err := ring.Seal(secret, []byte("constant-plaintext"))
		if err != nil {
			t.Fatalf("Seal: %v", err)
		}
		key := string(encrypted.Nonce)
		if _, duplicate := seen[key]; duplicate {
			t.Fatal("Seal reused a nonce")
		}
		seen[key] = struct{}{}
	}
}

func TestKeyRotationAcrossVersions(t *testing.T) {
	old := testKey(1)
	ring, err := NewKeyring("v1", map[string][]byte{"v1": old})
	if err != nil {
		t.Fatalf("NewKeyring: %v", err)
	}
	secret := ref("openai-main", credential.KindOAuthTokenSet)
	encrypted, err := ring.Seal(secret, []byte(`{"access":"a","refresh":"r"}`))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	rotated, err := NewKeyring("v2", map[string][]byte{"v1": old, "v2": testKey(7)})
	if err != nil {
		t.Fatalf("NewKeyring rotated: %v", err)
	}
	// Ciphertext from the retired active version still opens for re-sealing.
	got, err := rotated.Open(secret, encrypted)
	if err != nil {
		t.Fatalf("Open with retired version: %v", err)
	}
	if string(got) != `{"access":"a","refresh":"r"}` {
		t.Errorf("Open = %q", got)
	}

	resealed, err := rotated.Seal(secret, got)
	if err != nil {
		t.Fatalf("Seal on rotated ring: %v", err)
	}
	if resealed.KeyVersion != "v2" {
		t.Errorf("resealed KeyVersion = %q, want v2", resealed.KeyVersion)
	}
	// The retired-only ring must not open v2 ciphertext.
	if _, err := ring.Open(secret, resealed); err == nil {
		t.Fatal("old ring opened v2 ciphertext")
	}
}

func TestNewKeyringRejectsBadConfiguration(t *testing.T) {
	cases := []struct {
		name   string
		active string
		keys   map[string][]byte
	}{
		{name: "empty active version", active: "", keys: map[string][]byte{"v1": testKey(1)}},
		{name: "no keys", active: "v1", keys: nil},
		{name: "active version missing", active: "v2", keys: map[string][]byte{"v1": testKey(1)}},
		{name: "empty version name", active: "v1", keys: map[string][]byte{"": testKey(1)}},
		{name: "short key", active: "v1", keys: map[string][]byte{"v1": make([]byte, 16)}},
		{name: "long key", active: "v1", keys: map[string][]byte{"v1": make([]byte, 33)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewKeyring(tc.active, tc.keys); err == nil {
				t.Fatal("NewKeyring accepted an invalid configuration")
			}
		})
	}
}

func TestOpenRejectsUnknownKeyVersion(t *testing.T) {
	ring := newTestKeyring(t)
	secret := ref("openai-main", credential.KindAPIKey)
	encrypted, err := ring.Seal(secret, []byte("x"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	encrypted.KeyVersion = "v9"
	if _, err := ring.Open(secret, encrypted); err == nil {
		t.Fatal("Open accepted an unknown key version")
	}
}
