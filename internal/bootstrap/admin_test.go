package bootstrap

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/config"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
)

func TestResolveAdminHandlerDisabledAndWithRequestLogs(t *testing.T) {
	t.Setenv("KOKEKOKKOR_ADMIN_ENABLED", "false")
	disabled, err := resolveAdminHandler(config.Config{}, domaincatalog.Snapshot{}, nil, oauthRuntime{}, nil, nil)
	if err != nil {
		t.Fatalf("resolveAdminHandler disabled: %v", err)
	}
	if disabled != nil {
		t.Fatalf("disabled admin handler = %v, want nil", disabled)
	}

	t.Setenv("KOKEKOKKOR_ADMIN_ENABLED", "true")
	t.Setenv("KOKEKOKKOR_ADMIN_PASSWORD", "secret-admin-password")
	withLogs, err := resolveAdminHandlerWithLogs(
		config.Config{},
		domaincatalog.Snapshot{},
		nil,
		oauthRuntime{},
		nil,
		nil,
		usecase.NewRequestLogService(),
	)
	if err != nil {
		t.Fatalf("resolveAdminHandlerWithLogs: %v", err)
	}
	if withLogs == nil {
		t.Fatal("enabled admin handler is nil")
	}

	// The logs wrapper must sit inside SessionAuth so unauthenticated polling
	// still redirects to the login page instead of exposing request metadata.
	recorder := httptest.NewRecorder()
	withLogs.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/admin/logs/live", nil))
	if recorder.Code != http.StatusSeeOther || recorder.Header().Get("Location") != "/admin/login" {
		t.Fatalf("unauthenticated live logs = (%d, %q)", recorder.Code, recorder.Header().Get("Location"))
	}

	// Headless wins over the environment: an API-only deployment never mounts
	// the dashboard or its session surface.
	t.Setenv("KOKEKOKKOR_ADMIN_ENABLED", "true")
	headless, err := resolveAdminHandler(config.Config{Headless: true}, domaincatalog.Snapshot{}, nil, oauthRuntime{}, nil, nil)
	if err != nil {
		t.Fatalf("resolveAdminHandler headless: %v", err)
	}
	if headless != nil {
		t.Fatalf("headless admin handler = %v, want nil", headless)
	}
}
