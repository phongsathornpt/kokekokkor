// Package config parses gateway configuration from the environment. The
// resolved shapes and their validation live in internal/domain/config; the
// aliases below keep wiring code able to reference them through this package.
package config

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	domainconfig "github.com/phongsathornpt/kokekokkor/internal/domain/config"
)

// DefaultAnthropicVersion is sent upstream when a client does not supply
// Anthropic-Version itself.
const DefaultAnthropicVersion = "2023-06-01"

type (
	Config = domainconfig.Config
	HTTP   = domainconfig.HTTP
	MITM   = domainconfig.MITM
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
		HTTP:          HTTP{Addr: envOr("KOKEKOKKOR_ADDR", ":8080"), ShutdownTimeout: loadDurationEnv("KOKEKOKKOR_SHUTDOWN_TIMEOUT", 15*time.Second)},
		GatewayAPIKey: os.Getenv("KOKEKOKKOR_API_KEY"),
		DatabaseDSN:   databaseDSN,
		DataDir:       dataDir,
		Headless:      envBool("KOKEKOKKOR_HEADLESS"),
		MITM: MITM{
			Enabled:     strings.EqualFold(os.Getenv("KOKEKOKKOR_MITM_ENABLED"), "true") || os.Getenv("KOKEKOKKOR_MITM_ENABLED") == "1",
			ListenAddr:  envOr("KOKEKOKKOR_MITM_ADDR", "127.0.0.1:443"),
			DataDir:     os.Getenv("KOKEKOKKOR_MITM_DATA_DIR"),
			UpstreamDNS: envOr("KOKEKOKKOR_MITM_UPSTREAM_DNS", "8.8.8.8:53"),
			DebugDump:   strings.EqualFold(os.Getenv("KOKEKOKKOR_MITM_DEBUG_DUMP"), "true") || os.Getenv("KOKEKOKKOR_MITM_DEBUG_DUMP") == "1",
		},
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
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

// envBool reports whether an environment variable is set to a truthy value
// ("true", "1", "on", "yes"). Unset or unrecognized values are false.
func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "true", "1", "on", "yes":
		return true
	default:
		return false
	}
}
