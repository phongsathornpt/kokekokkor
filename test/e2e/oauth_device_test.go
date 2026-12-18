package e2e_test

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestE2E_OpenCodeGoDeviceOAuthAdminSurface(t *testing.T) {
	env := setupE2E(t, false)
	admin := newAdminTestClient(t, env.serverURL, env.adminPassword)
	admin.createProvider(t, "opencode-go", "openai", "https://opencode.ai/inference/go/openai/v1", "")

	resp, err := admin.client.Get(env.serverURL + "/admin/providers")
	if err != nil {
		t.Fatalf("GET /admin/providers error = %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read providers body error = %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/providers status = %d, want 200: %s", resp.StatusCode, string(body))
	}
	page := string(body)
	for _, want := range []string{
		`data-device-oauth="opencode-go"`,
		`hx-post="/admin/oauth/opencode-go/device/start"`,
		`data-provider-id="opencode-go"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("providers page missing %q", want)
		}
	}

	unauth, err := env.client.PostForm(env.serverURL+"/admin/oauth/opencode-go/device/start", url.Values{})
	if err != nil {
		t.Fatalf("unauthenticated device start error = %v", err)
	}
	unauth.Body.Close()
	if unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated device start status = %d, want 401", unauth.StatusCode)
	}

	noCSRF, err := admin.client.PostForm(env.serverURL+"/admin/oauth/opencode-go/device/start", url.Values{})
	if err != nil {
		t.Fatalf("CSRF-less device start error = %v", err)
	}
	noCSRF.Body.Close()
	if noCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("CSRF-less device start status = %d, want 403", noCSRF.StatusCode)
	}
}
