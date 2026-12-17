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

func TestProviderValidateDeviceFlowNeedsDeviceEndpoints(t *testing.T) {
	device := Provider{
		ID:            "opencode-go",
		ClientID:      "opencode-cli",
		Flow:          FlowDeviceCode,
		DeviceCodeURL: "https://opencode.ai/console/auth/device/code",
		TokenURL:      "https://opencode.ai/console/auth/device/token",
	}
	if err := device.Validate(); err != nil {
		t.Fatalf("valid device provider rejected: %v", err)
	}
	device.DeviceCodeURL = "http://opencode.ai/console/auth/device/code"
	if err := device.Validate(); err == nil {
		t.Fatal("http device code URL accepted")
	}
	device.DeviceCodeURL = "https://opencode.ai/console/auth/device/code"
	device.TokenURL = ""
	if err := device.Validate(); err == nil {
		t.Fatal("missing token URL accepted")
	}
}

func TestProviderEffectiveFlowDefaultsToAuthorizationCode(t *testing.T) {
	if got := (Provider{}).EffectiveFlow(); got != FlowAuthorizationCode {
		t.Fatalf("EffectiveFlow() = %q, want authorization_code", got)
	}
}
