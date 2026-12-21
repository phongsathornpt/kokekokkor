// Package config holds the resolved gateway configuration shapes. Environment
// parsing stays in internal/config; the data types and their validation live
// here so the domain layer owns every durable data shape.
package config

import (
	"fmt"
	"net"
	"time"
)

type Config struct {
	HTTP          HTTP
	GatewayAPIKey string
	DatabaseDSN   string
	DataDir       string
	MITM          MITM
	// Headless runs the gateway as an API-only service: the admin dashboard
	// and session surface are not mounted. Set by KOKEKOKKOR_HEADLESS or the
	// `kokekokkor --headless` flag.
	Headless bool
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
// gateway: missing listener settings or invalid MITM listener settings.
func (c Config) Validate() error {
	if c.HTTP.Addr == "" {
		return fmt.Errorf("http address must not be empty")
	}
	if c.HTTP.ShutdownTimeout <= 0 {
		return fmt.Errorf("http shutdown timeout must be positive")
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
