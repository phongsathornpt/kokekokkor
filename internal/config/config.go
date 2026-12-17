// Package config parses gateway configuration from the environment. The
// resolved shapes and their validation live in internal/domain/config; the
// aliases below keep wiring code able to reference them through this package.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	domainconfig "github.com/phongsathornpt/kokekokkor/internal/domain/config"
)

type (
	Config           = domainconfig.Config
	HTTP             = domainconfig.HTTP
	OpenAICompatible = domainconfig.OpenAICompatible
	Anthropic        = domainconfig.Anthropic
	Gemini           = domainconfig.Gemini
	ModelRouteTarget = domainconfig.ModelRouteTarget
	MITM             = domainconfig.MITM
)

func Load() (Config, error) {
	dataDir, dataDirErr := EnsureDataDir()
	if dataDirErr != nil {
		dataDir = ""
	}
	databaseDSN := strings.TrimSpace(os.Getenv("KOKEKOKKOR_DATABASE_DSN"))
	if databaseDSN == "" && dataDir != "" {
		databaseDSN = filepath.Join(dataDir, "kokekokkor.db")
	}
	cfg := Config{
		HTTP:              HTTP{Addr: envOr("KOKEKOKKOR_ADDR", ":8080"), ShutdownTimeout: loadDurationEnv("KOKEKOKKOR_SHUTDOWN_TIMEOUT", 15*time.Second)},
		GatewayAPIKey:     os.Getenv("KOKEKOKKOR_API_KEY"),
		DatabaseDSN:       databaseDSN,
		DataDir:           dataDir,
		DefaultProviderID: os.Getenv("KOKEKOKKOR_DEFAULT_PROVIDER_ID"),
		ModelRoutes:       make(map[string][]ModelRouteTarget),
		Anthropic: Anthropic{
			ID:      envOr("KOKEKOKKOR_ANTHROPIC_PROVIDER_ID", "anthropic"),
			BaseURL: os.Getenv("KOKEKOKKOR_ANTHROPIC_BASE_URL"),
			APIKey:  os.Getenv("KOKEKOKKOR_ANTHROPIC_API_KEY"),
			Version: envOr("KOKEKOKKOR_ANTHROPIC_VERSION", "2023-06-01"),
		},
		Gemini: Gemini{
			ID:      envOr("KOKEKOKKOR_GEMINI_PROVIDER_ID", "gemini"),
			BaseURL: os.Getenv("KOKEKOKKOR_GEMINI_BASE_URL"),
			APIKey:  os.Getenv("KOKEKOKKOR_GEMINI_API_KEY"),
		},
		MITM: MITM{
			Enabled:     strings.EqualFold(os.Getenv("KOKEKOKKOR_MITM_ENABLED"), "true") || os.Getenv("KOKEKOKKOR_MITM_ENABLED") == "1",
			ListenAddr:  envOr("KOKEKOKKOR_MITM_ADDR", "127.0.0.1:443"),
			DataDir:     os.Getenv("KOKEKOKKOR_MITM_DATA_DIR"),
			UpstreamDNS: envOr("KOKEKOKKOR_MITM_UPSTREAM_DNS", "8.8.8.8:53"),
			DebugDump:   strings.EqualFold(os.Getenv("KOKEKOKKOR_MITM_DEBUG_DUMP"), "true") || os.Getenv("KOKEKOKKOR_MITM_DEBUG_DUMP") == "1",
		},
	}

	if raw := os.Getenv("KOKEKOKKOR_PROVIDERS_JSON"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.Providers); err != nil {
			return Config{}, fmt.Errorf("parse KOKEKOKKOR_PROVIDERS_JSON: %w", err)
		}
	} else if baseURL := os.Getenv("KOKEKOKKOR_OPENAI_BASE_URL"); baseURL != "" {
		providerID := envOr("KOKEKOKKOR_OPENAI_PROVIDER_ID", "default")
		cfg.Providers = []OpenAICompatible{{
			ID:      providerID,
			BaseURL: baseURL,
			APIKey:  os.Getenv("KOKEKOKKOR_OPENAI_API_KEY"),
		}}
		if cfg.DefaultProviderID == "" {
			cfg.DefaultProviderID = providerID
		}
	}

	if raw := os.Getenv("KOKEKOKKOR_MODEL_ROUTES_JSON"); raw != "" {
		routes, err := parseModelRoutes(raw)
		if err != nil {
			return Config{}, fmt.Errorf("parse KOKEKOKKOR_MODEL_ROUTES_JSON: %w", err)
		}
		cfg.ModelRoutes = routes
	}

	if cfg.DefaultProviderID == "" && len(cfg.Providers) == 1 {
		cfg.DefaultProviderID = cfg.Providers[0].ID
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func parseModelRoutes(raw string) (map[string][]ModelRouteTarget, error) {
	var encoded map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &encoded); err != nil {
		return nil, err
	}

	routes := make(map[string][]ModelRouteTarget, len(encoded))
	for model, value := range encoded {
		trimmed := strings.TrimSpace(string(value))
		if trimmed == "" {
			return nil, fmt.Errorf("model route %q has an empty value", model)
		}

		switch trimmed[0] {
		case '"':
			var providerID string
			if err := json.Unmarshal(value, &providerID); err != nil {
				return nil, fmt.Errorf("model route %q: %w", model, err)
			}
			routes[model] = []ModelRouteTarget{{ProviderID: providerID}}
		case '{':
			var target ModelRouteTarget
			if err := json.Unmarshal(value, &target); err != nil {
				return nil, fmt.Errorf("model route %q: %w", model, err)
			}
			routes[model] = []ModelRouteTarget{target}
		case '[':
			var targets []ModelRouteTarget
			if err := json.Unmarshal(value, &targets); err != nil {
				return nil, fmt.Errorf("model route %q: %w", model, err)
			}
			routes[model] = targets
		default:
			return nil, fmt.Errorf("model route %q must be a provider string, target object, or target array", model)
		}
	}
	return routes, nil
}

func loadDurationEnv(key string, fallback time.Duration) time.Duration {
	if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
			return parsed
		}
	}
	return fallback
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
