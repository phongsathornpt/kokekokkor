package model

import "testing"

func TestProvidersDataCounts(t *testing.T) {
	data := ProvidersData{
		Providers: []ProviderView{
			{ID: "opencode-go", Enabled: true, APIKey: false, OAuthAvailable: true, OAuthConnected: true},
			{ID: "anthropic", Enabled: true, APIKey: true},
			{ID: "gemini-disabled", Enabled: false, APIKey: true},
		},
	}
	if got := data.EnabledCount(); got != 2 {
		t.Fatalf("EnabledCount() = %d, want 2", got)
	}
	if got := data.APIKeyCount(); got != 2 {
		t.Fatalf("APIKeyCount() = %d, want 2", got)
	}
	if got := data.OAuthCount(); got != 1 {
		t.Fatalf("OAuthCount() = %d, want 1", got)
	}
	if !data.HasOAuthProviders() {
		t.Fatal("HasOAuthProviders() = false, want true")
	}
}
