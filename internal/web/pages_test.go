package web

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

func TestAdminOverviewComposesShellAndFeature(t *testing.T) {
	var buf bytes.Buffer
	chrome := model.Chrome{
		ActiveSection:   "overview",
		CSRF:            "csrf-token",
		ProviderEnabled: 1,
		ProviderTotal:   1,
		RouteTotal:      1,
		MITMConfigured:  true,
	}
	data := model.OverviewData{
		ProviderEnabled: 1,
		ProviderTotal:   1,
		Providers:       []model.ProviderView{{ID: "anthropic", Protocol: "anthropic", BaseURL: "https://api.anthropic.com", Enabled: true}},
	}
	if err := AdminOverview(chrome, data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render admin overview: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		`id="admin-alerts"`,
		`aria-label="Primary sidebar"`,
		`href="/admin/providers"`,
		`href="/admin/routes"`,
		`href="/admin/mitm"`,
		`href="/admin/diagnostics"`,
		`aria-current="page"`,
		`/admin/assets/tailwind.browser.min.js`,
		`/admin/assets/htmx.min.js`,
		`/admin/assets/admin.js`,
		`data-provider-id="anthropic"`,
		`name="csrf_token" value="csrf-token"`,
		`Local control plane`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("composed admin page missing %q", want)
		}
	}
}

func TestAdminLoginAndMutationWrappers(t *testing.T) {
	var buf bytes.Buffer
	if err := AdminLogin(model.LoginData{Message: "invalid password"}).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "invalid password") {
		t.Error("login wrapper dropped message")
	}
	buf.Reset()
	if err := MutationError("invalid_request", "bad url").Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `data-error-code="invalid_request"`) {
		t.Error("mutation error wrapper missing error code")
	}
}
