package config

import (
	"strings"
	"testing"
	"time"
)

func validConfig() Config {
	return Config{
		HTTP:          HTTP{Addr: ":8080", ShutdownTimeout: 15 * time.Second},
		Providers:     []OpenAICompatible{{ID: "primary", BaseURL: "https://primary.example/v1", APIKey: "sk-test"}},
		ModelRoutes:   map[string][]ModelRouteTarget{"gpt-4o": {{ProviderID: "primary"}}},
		GatewayAPIKey: "sk-gateway",
	}
}

func TestValidateAcceptsValidConfig(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestValidateRejectsBadHTTPBlock(t *testing.T) {
	missingAddr := validConfig()
	missingAddr.HTTP.Addr = ""
	if err := missingAddr.Validate(); err == nil {
		t.Fatal("empty http address accepted")
	}

	zeroTimeout := validConfig()
	zeroTimeout.HTTP.ShutdownTimeout = 0
	if err := zeroTimeout.Validate(); err == nil {
		t.Fatal("zero shutdown timeout accepted")
	}

	negativeTimeout := validConfig()
	negativeTimeout.HTTP.ShutdownTimeout = -time.Second
	if err := negativeTimeout.Validate(); err == nil {
		t.Fatal("negative shutdown timeout accepted")
	}
}

func TestValidateRejectsDuplicateProviderID(t *testing.T) {
	cfg := validConfig()
	cfg.Providers = append(cfg.Providers, OpenAICompatible{ID: "primary", BaseURL: "https://other.example/v1"})
	err := cfg.Validate()
	if err == nil {
		t.Fatal("duplicate provider ID accepted")
	}
	if !strings.Contains(err.Error(), "duplicate provider ID") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateRejectsBadBaseURL(t *testing.T) {
	for name, baseURL := range map[string]string{
		"empty":     "",
		"no scheme": "primary.example/v1",
		"bad":       "://nope",
		"no host":   "https://",
	} {
		cfg := validConfig()
		cfg.Providers[0].BaseURL = baseURL
		if err := cfg.Validate(); err == nil {
			t.Fatalf("%s base URL %q accepted", name, baseURL)
		}
	}
}

func TestValidateRejectsRouteToUnknownProvider(t *testing.T) {
	cfg := validConfig()
	cfg.ModelRoutes["gpt-4o-mini"] = []ModelRouteTarget{{ProviderID: "ghost"}}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("route to unknown provider accepted")
	}
	if !strings.Contains(err.Error(), "unknown provider") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateRejectsEmptyRouteTargets(t *testing.T) {
	cfg := validConfig()
	cfg.ModelRoutes["empty"] = nil
	if err := cfg.Validate(); err == nil {
		t.Fatal("route without targets accepted")
	}
}

func TestValidateRejectsUnknownDefaultProvider(t *testing.T) {
	cfg := validConfig()
	cfg.DefaultProviderID = "ghost"
	if err := cfg.Validate(); err == nil {
		t.Fatal("unknown default provider accepted")
	}
}

func TestValidateAcceptsConfiguredDefaultProvider(t *testing.T) {
	cfg := validConfig()
	cfg.DefaultProviderID = "primary"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("configured default provider rejected: %v", err)
	}
}

func TestValidateAnthropicAndGeminiProviders(t *testing.T) {
	cfg := validConfig()
	cfg.Anthropic = Anthropic{ID: "claude", BaseURL: "https://claude.example", Version: "2023-06-01"}
	cfg.Gemini = Gemini{ID: "gem", BaseURL: "https://gem.example"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid multi-provider config rejected: %v", err)
	}

	noVersion := validConfig()
	noVersion.Anthropic = Anthropic{ID: "claude", BaseURL: "https://claude.example"}
	if err := noVersion.Validate(); err == nil {
		t.Fatal("Anthropic provider without version accepted")
	}

	collision := validConfig()
	collision.Anthropic = Anthropic{ID: "primary", BaseURL: "https://claude.example", Version: "2023-06-01"}
	if err := collision.Validate(); err == nil {
		t.Fatal("Anthropic provider reusing an OpenAI-compatible ID accepted")
	}
}
