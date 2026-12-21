package config

import (
	"os"
	"strings"
	"time"

	domainconfig "github.com/phongsathornpt/kokekokkor/internal/domain/config"
)

const (
	DefaultAdminPassword   = "admin"
	defaultAdminSessionTTL = 8 * time.Hour
)

type Admin = domainconfig.Admin

// LoadAdmin resolves the admin dashboard configuration. Headless mode always
// disables the dashboard, even if KOKEKOKKOR_ADMIN_ENABLED is truthy: the
// operator asked for an API-only surface. Otherwise an explicit
// KOKEKOKKOR_ADMIN_ENABLED=false/0/off/no disables it, and any other value
// (or unset) keeps the default of enabled.
func LoadAdmin(cfg Config) Admin {
	if cfg.Headless {
		return Admin{Enabled: false}
	}
	if raw := strings.TrimSpace(os.Getenv("KOKEKOKKOR_ADMIN_ENABLED")); raw != "" {
		lower := strings.ToLower(raw)
		if lower == "false" || lower == "0" || lower == "off" || lower == "no" {
			return Admin{Enabled: false}
		}
	}

	password := os.Getenv("KOKEKOKKOR_ADMIN_PASSWORD")
	if password == "" {
		password = cfg.GatewayAPIKey
	}
	return Admin{Enabled: true, Password: password, SessionTTL: defaultAdminSessionTTL}
}
