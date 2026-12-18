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
		`href="/admin/logs"`,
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

func TestAdminProvidersOffersDeviceOAuthOnlyForDeviceProfiles(t *testing.T) {
	data := model.ProvidersData{
		CSRF:     "csrf-token",
		Editable: true,
		Providers: []model.ProviderView{
			{ID: "opencode-go", Protocol: "openai", BaseURL: "https://opencode.ai/inference/go/openai/v1", Enabled: true, OAuthAvailable: true, OAuthDevice: true},
		},
	}
	var buf bytes.Buffer
	if err := AdminProviders(model.Chrome{ActiveSection: "providers", CSRF: "csrf-token"}, data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render providers: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		`data-device-oauth="opencode-go"`,
		`hx-post="/admin/oauth/opencode-go/device/start"`,
		`data-provider-id="opencode-go"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("providers HTML missing %q", want)
		}
	}
	if strings.Contains(html, `action="/admin/oauth/opencode-go/start"`) {
		t.Error("device provider also rendered the authorization-code start form")
	}
}

func TestAdminDeviceOAuthFragmentRendersPollingAndTerminalStates(t *testing.T) {
	var buf bytes.Buffer
	pending := model.DeviceOAuthView{
		ProviderID:              "opencode-go",
		CSRF:                    "csrf-token",
		FlowID:                  "flow-1",
		UserCode:                "ABCD-EFGH",
		VerificationURIComplete: "https://opencode.ai/console/device?code=ABCD-EFGH",
		PollTrigger:             "every 5s",
		Message:                 "Waiting for approval",
	}
	if err := AdminDeviceOAuth(pending).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render pending device OAuth: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		`data-device-user-code="ABCD-EFGH"`,
		`href="https://opencode.ai/console/device?code=ABCD-EFGH"`,
		`hx-post="/admin/oauth/opencode-go/device/poll"`,
		`hx-trigger="every 5s"`,
		`name="flow_id" value="flow-1"`,
		`name="csrf_token" value="csrf-token"`,
		`hx-post="/admin/oauth/opencode-go/device/cancel"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("pending fragment missing %q", want)
		}
	}

	buf.Reset()
	terminal := model.DeviceOAuthView{
		ProviderID: "opencode-go",
		CSRF:       "csrf-token",
		Error:      true,
		ErrorCode:  "access_denied",
		Message:    "Sign-in was denied",
	}
	if err := AdminDeviceOAuth(terminal).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render terminal device OAuth: %v", err)
	}
	html = buf.String()
	if !strings.Contains(html, `data-device-error="access_denied"`) {
		t.Error("terminal fragment missing error code")
	}
	if strings.Contains(html, "hx-trigger=") {
		t.Error("terminal fragment kept polling active")
	}
	if !strings.Contains(html, `hx-post="/admin/oauth/opencode-go/device/start"`) {
		t.Error("terminal fragment missing retry form")
	}
}
