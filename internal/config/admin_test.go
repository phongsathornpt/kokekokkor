package config

import "testing"

func TestLoadAdminHeadlessDisablesDashboard(t *testing.T) {
	t.Setenv("KOKEKOKKOR_ADMIN_ENABLED", "true")
	t.Setenv("KOKEKOKKOR_ADMIN_PASSWORD", "secret")
	cfg := Config{Headless: true, GatewayAPIKey: "gateway-key"}
	if admin := LoadAdmin(cfg); admin.Enabled {
		t.Fatalf("headless admin enabled = true, want false")
	}
}

func TestLoadAdminEnvDisablesDashboard(t *testing.T) {
	for _, raw := range []string{"false", "0", "off", "no"} {
		t.Run(raw, func(t *testing.T) {
			t.Setenv("KOKEKOKKOR_ADMIN_ENABLED", raw)
			if admin := LoadAdmin(Config{}); admin.Enabled {
				t.Fatalf("KOKEKOKKOR_ADMIN_ENABLED=%q enabled admin, want disabled", raw)
			}
		})
	}
}

func TestLoadAdminDefaultsEnabledWithGatewayKeyPassword(t *testing.T) {
	t.Setenv("KOKEKOKKOR_ADMIN_ENABLED", "")
	t.Setenv("KOKEKOKKOR_ADMIN_PASSWORD", "")
	admin := LoadAdmin(Config{GatewayAPIKey: "gateway-key"})
	if !admin.Enabled {
		t.Fatal("default admin enabled = false, want true")
	}
	if admin.Password != "gateway-key" {
		t.Fatalf("admin password = %q, want gateway key fallback", admin.Password)
	}
	if admin.SessionTTL <= 0 {
		t.Fatalf("admin session TTL = %v, want positive", admin.SessionTTL)
	}
}
