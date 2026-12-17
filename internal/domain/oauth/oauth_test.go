package oauth

import "testing"

func TestProviderValidateRejectsMissingIdentity(t *testing.T) {
	if err := (Provider{ClientID: "client"}).Validate(); err == nil {
		t.Fatal("empty provider ID accepted")
	}
	if err := (Provider{ID: "gemini"}).Validate(); err == nil {
		t.Fatal("empty client ID accepted")
	}
}

func TestProviderValidateRequiresHTTPS(t *testing.T) {
	provider := Provider{
		ID:               "gemini",
		ClientID:         "client",
		AuthorizationURL: "http://accounts.example/authorize",
		TokenURL:         "https://accounts.example/token",
	}
	if err := provider.Validate(); err == nil {
		t.Fatal("http authorization URL accepted")
	}
}

func TestProviderValidateIsDeterministic(t *testing.T) {
	// Both URLs are invalid. The authorization URL must always be reported
	// first; iterating a map here made the message nondeterministic.
	provider := Provider{ID: "gemini", ClientID: "client", AuthorizationURL: "nope", TokenURL: "nope"}
	first := provider.Validate()
	if first == nil {
		t.Fatal("invalid URLs accepted")
	}
	for attempt := 0; attempt < 200; attempt++ {
		if err := provider.Validate(); err.Error() != first.Error() {
			t.Fatalf("unstable error: %q then %q", first, err)
		}
	}
	want := `OAuth provider "gemini" authorization URL must be an absolute HTTPS URL`
	if first.Error() != want {
		t.Fatalf("want %q, got %q", want, first)
	}
}
