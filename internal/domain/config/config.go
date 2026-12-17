// Package config holds the resolved gateway configuration shapes. Environment
// parsing stays in internal/config; the data types and their validation live
// here so the domain layer owns every durable data shape.
package config

import (
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

type Config struct {
	HTTP              HTTP
	GatewayAPIKey     string
	DatabaseDSN       string
	DataDir           string
	Providers         []OpenAICompatible
	DefaultProviderID string
	ModelRoutes       map[string][]ModelRouteTarget
	Anthropic         Anthropic
	Gemini            Gemini
	MITM              MITM
}

type MITM struct {
	Enabled     bool
	ListenAddr  string
	DataDir     string
	UpstreamDNS string
	DebugDump   bool
}

type HTTP struct {
	Addr string
	// ShutdownTimeout bounds graceful drain of in-flight requests (including
	// SSE and Realtime streams) before the listener is force-closed.
	ShutdownTimeout time.Duration
}

type OpenAICompatible struct {
	ID      string `json:"id"`
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key"`
}

type Anthropic struct {
	ID      string
	BaseURL string
	APIKey  string
	Version string
}

type Gemini struct {
	ID      string
	BaseURL string
	APIKey  string
}

type ModelRouteTarget struct {
	ProviderID string `json:"provider"`
	Model      string `json:"model,omitempty"`
}

type Admin struct {
	Enabled    bool
	Password   string
	SessionTTL time.Duration
}

type OAuthProfile struct {
	Kind                string            `json:"kind,omitempty"`
	ProviderID          string            `json:"provider_id"`
	ClientID            string            `json:"client_id"`
	ClientSecret        string            `json:"client_secret,omitempty"`
	AuthorizationURL    string            `json:"authorization_url,omitempty"`
	TokenURL            string            `json:"token_url,omitempty"`
	Scopes              []string          `json:"scopes,omitempty"`
	AuthorizationParams map[string]string `json:"authorization_params,omitempty"`
}

type OAuth struct {
	PublicBaseURL           string
	GeminiClientID          string
	AntigravityClientID     string
	AntigravityClientSecret string
	Profiles                []OAuthProfile
}

type CredentialEncryption struct {
	ActiveKeyVersion string
	Keys             map[string][]byte
}

// Validate rejects a configuration that could not be wired into a working
// gateway: missing listener settings, colliding provider IDs, unreachable
// base URLs, or model routes that reference providers that do not exist.
func (c Config) Validate() error {
	if c.HTTP.Addr == "" {
		return fmt.Errorf("http address must not be empty")
	}
	if c.HTTP.ShutdownTimeout <= 0 {
		return fmt.Errorf("http shutdown timeout must be positive")
	}

	providers := make(map[string]string, len(c.Providers)+2)
	for _, configured := range c.Providers {
		if strings.TrimSpace(configured.ID) == "" {
			return fmt.Errorf("provider ID must not be empty")
		}
		if previous, exists := providers[configured.ID]; exists {
			return fmt.Errorf("duplicate provider ID %q already used by %s", configured.ID, previous)
		}
		if err := validateBaseURL(configured.BaseURL); err != nil {
			return fmt.Errorf("provider %q: %w", configured.ID, err)
		}
		providers[configured.ID] = "OpenAI-compatible provider"
	}

	if c.Anthropic.BaseURL != "" {
		if strings.TrimSpace(c.Anthropic.ID) == "" {
			return fmt.Errorf("Anthropic provider ID must not be empty")
		}
		if previous, exists := providers[c.Anthropic.ID]; exists {
			return fmt.Errorf("duplicate provider ID %q already used by %s", c.Anthropic.ID, previous)
		}
		if strings.TrimSpace(c.Anthropic.Version) == "" {
			return fmt.Errorf("Anthropic version must not be empty")
		}
		if err := validateBaseURL(c.Anthropic.BaseURL); err != nil {
			return fmt.Errorf("Anthropic provider %q: %w", c.Anthropic.ID, err)
		}
		providers[c.Anthropic.ID] = "Anthropic provider"
	}

	if c.Gemini.BaseURL != "" {
		if strings.TrimSpace(c.Gemini.ID) == "" {
			return fmt.Errorf("Gemini provider ID must not be empty")
		}
		if previous, exists := providers[c.Gemini.ID]; exists {
			return fmt.Errorf("duplicate provider ID %q already used by %s", c.Gemini.ID, previous)
		}
		if err := validateBaseURL(c.Gemini.BaseURL); err != nil {
			return fmt.Errorf("Gemini provider %q: %w", c.Gemini.ID, err)
		}
		providers[c.Gemini.ID] = "Gemini provider"
	}

	if c.DefaultProviderID != "" {
		found := false
		for _, configured := range c.Providers {
			if configured.ID == c.DefaultProviderID {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("default provider %q is not a configured OpenAI-compatible provider", c.DefaultProviderID)
		}
	}

	for model, route := range c.ModelRoutes {
		if strings.TrimSpace(model) == "" {
			return fmt.Errorf("model route name must not be empty")
		}
		if len(route) == 0 {
			return fmt.Errorf("model route %q must have at least one target", model)
		}
		for _, target := range route {
			if _, ok := providers[target.ProviderID]; !ok {
				return fmt.Errorf("model route %q references unknown provider %q", model, target.ProviderID)
			}
		}
	}
	if c.MITM.Enabled {
		if _, _, err := net.SplitHostPort(c.MITM.ListenAddr); err != nil {
			return fmt.Errorf("invalid MITM listen address %q: %w", c.MITM.ListenAddr, err)
		}
	}
	if c.MITM.UpstreamDNS != "" {
		if _, _, err := net.SplitHostPort(c.MITM.UpstreamDNS); err != nil {
			return fmt.Errorf("invalid MITM upstream DNS %q: %w", c.MITM.UpstreamDNS, err)
		}
	}
	return nil
}

func validateBaseURL(raw string) error {
	if raw == "" {
		return fmt.Errorf("base URL must not be empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse base URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("base URL must use http or https")
	}
	if u.Host == "" {
		return fmt.Errorf("base URL must include a host")
	}
	return nil
}
