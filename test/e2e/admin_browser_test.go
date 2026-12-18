package e2e_test

import (
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// TestAdminDashboardInBrowser drives the admin UI through a real Chromium
// instance. The gateway is started in-process by setupE2E; Playwright only
// drives the browser.
func TestAdminDashboardInBrowser(t *testing.T) {
	env := setupE2E(t, false)

	if err := playwright.Install(&playwright.RunOptions{Browsers: []string{"chromium"}, Verbose: false}); err != nil {
		t.Fatalf("playwright.Install() error = %v", err)
	}
	pw, err := playwright.Run()
	if err != nil {
		t.Fatalf("playwright.Run() error = %v", err)
	}
	t.Cleanup(func() { _ = pw.Stop() })

	browser, err := pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{Headless: playwright.Bool(true)})
	if err != nil {
		t.Fatalf("chromium.Launch() error = %v", err)
	}
	t.Cleanup(func() { _ = browser.Close() })

	assert := playwright.NewPlaywrightAssertions()

	newPage := func(t *testing.T) playwright.Page {
		t.Helper()
		context, err := browser.NewContext()
		if err != nil {
			t.Fatalf("browser.NewContext() error = %v", err)
		}
		t.Cleanup(func() { _ = context.Close() })
		page, err := context.NewPage()
		if err != nil {
			t.Fatalf("context.NewPage() error = %v", err)
		}
		return page
	}

	signIn := func(page playwright.Page) {
		if _, err := page.Goto(env.serverURL + "/admin/login"); err != nil {
			t.Fatalf("goto /admin/login error = %v", err)
		}
		if err := page.GetByLabel("Password").Fill(env.adminPassword); err != nil {
			t.Fatalf("fill password error = %v", err)
		}
		if err := page.GetByRole(*playwright.AriaRoleButton, playwright.PageGetByRoleOptions{Name: "Sign in"}).Click(); err != nil {
			t.Fatalf("click Sign in error = %v", err)
		}
	}

	t.Run("anonymous visitors are redirected to the login page", func(t *testing.T) {
		page := newPage(t)
		if _, err := page.Goto(env.serverURL + "/admin"); err != nil {
			t.Fatalf("goto /admin error = %v", err)
		}
		assert.Page(page).ToHaveURL(regexp.MustCompile(`/admin/login$`))
		assert.Locator(page.GetByRole(*playwright.AriaRoleButton, playwright.PageGetByRoleOptions{Name: "Sign in"})).ToBeVisible()
	})

	t.Run("an incorrect password is rejected", func(t *testing.T) {
		page := newPage(t)
		if _, err := page.Goto(env.serverURL + "/admin/login"); err != nil {
			t.Fatalf("goto /admin/login error = %v", err)
		}
		if err := page.GetByLabel("Password").Fill("wrong-password"); err != nil {
			t.Fatalf("fill password error = %v", err)
		}
		if err := page.GetByRole(*playwright.AriaRoleButton, playwright.PageGetByRoleOptions{Name: "Sign in"}).Click(); err != nil {
			t.Fatalf("click Sign in error = %v", err)
		}
		assert.Locator(page.Locator(".error")).ToHaveText("invalid password")
	})

	t.Run("signed-in admins see the configured providers", func(t *testing.T) {
		page := newPage(t)
		signIn(page)
		assert.Page(page).ToHaveURL(regexp.MustCompile(`/admin$`))
		assert.Locator(page.GetByText("Gateway administration")).ToBeVisible()
		cards := page.Locator("section.card")
		for _, provider := range []string{"openai", "anthropic", "gemini"} {
			assert.Locator(cards.Filter(playwright.LocatorFilterOptions{HasText: provider})).ToBeVisible()
		}
	})

	t.Run("the session cookie is invisible to page scripts", func(t *testing.T) {
		page := newPage(t)
		signIn(page)
		value, err := page.Evaluate("() => document.cookie")
		if err != nil {
			t.Fatalf("evaluate document.cookie error = %v", err)
		}
		if value != "" {
			t.Fatalf("document.cookie = %q, want empty (session cookie must be HttpOnly)", value)
		}
	})

	t.Run("the login page sets strict security headers", func(t *testing.T) {
		page := newPage(t)
		response, err := page.Goto(env.serverURL + "/admin/login")
		if err != nil {
			t.Fatalf("goto /admin/login error = %v", err)
		}
		headers := response.Headers()
		if got := headers["x-frame-options"]; got != "DENY" {
			t.Fatalf("x-frame-options = %q, want DENY", got)
		}
		if got := headers["x-content-type-options"]; got != "nosniff" {
			t.Fatalf("x-content-type-options = %q, want nosniff", got)
		}
		if got := headers["referrer-policy"]; got != "no-referrer" {
			t.Fatalf("referrer-policy = %q, want no-referrer", got)
		}
		csp := headers["content-security-policy"]
		for _, want := range []string{"default-src 'none'", "script-src 'self'", "frame-ancestors 'none'"} {
			if !strings.Contains(csp, want) {
				t.Fatalf("content-security-policy = %q, missing %q", csp, want)
			}
		}
	})

	t.Run("failed mutations surface a dismissible inline alert", func(t *testing.T) {
		page := newPage(t)
		signIn(page)
		if _, err := page.Goto(env.serverURL + "/admin/providers"); err != nil {
			t.Fatalf("goto /admin/providers error = %v", err)
		}
		if _, err := page.WaitForFunction("() => window.htmx !== undefined", nil); err != nil {
			t.Fatalf("htmx did not load: %v", err)
		}
		row := page.Locator("tr[data-provider-row='anthropic']")
		if err := row.GetByRole(*playwright.AriaRoleButton, playwright.LocatorGetByRoleOptions{Name: "Edit"}).Click(); err != nil {
			t.Fatalf("click Edit provider error = %v", err)
		}
		editor := page.Locator("[data-editor-row='anthropic']")
		form := editor.Locator("form[hx-post='/admin/providers/update']")
		if err := form.GetByLabel("base URL").Fill("not-a-valid-url"); err != nil {
			t.Fatalf("fill base URL error = %v", err)
		}
		if err := form.GetByRole(*playwright.AriaRoleButton, playwright.LocatorGetByRoleOptions{Name: "Save provider"}).Click(); err != nil {
			t.Fatalf("click Save provider error = %v", err)
		}
		assert.Locator(page.Locator("#admin-alerts .alert")).ToBeVisible()
		assert.Locator(page.Locator("#admin-alerts .alert")).ToHaveAttribute("data-error-code", "invalid_request")
		if err := page.GetByRole(*playwright.AriaRoleButton, playwright.PageGetByRoleOptions{Name: "Dismiss notification"}).Click(); err != nil {
			t.Fatalf("click Dismiss notification error = %v", err)
		}
		assert.Locator(page.Locator("#admin-alerts .alert")).ToHaveCount(0)
	})

	t.Run("navigates across Providers, Routes, and Diagnostics sections", func(t *testing.T) {
		page := newPage(t)
		signIn(page)
		if _, err := page.WaitForFunction("() => window.htmx !== undefined", nil); err != nil {
			t.Fatalf("htmx did not load: %v", err)
		}
		if err := page.GetByRole(*playwright.AriaRoleLink, playwright.PageGetByRoleOptions{Name: "Providers"}).First().Click(); err != nil {
			t.Fatalf("click Providers link error = %v", err)
		}
		assert.Page(page).ToHaveURL(regexp.MustCompile(`/admin/providers$`))
		assert.Locator(page.GetByRole(*playwright.AriaRoleHeading, playwright.PageGetByRoleOptions{Name: "Providers"})).ToBeVisible()

		if err := page.GetByRole(*playwright.AriaRoleLink, playwright.PageGetByRoleOptions{Name: "Routes & Defaults"}).First().Click(); err != nil {
			t.Fatalf("click Routes link error = %v", err)
		}
		assert.Page(page).ToHaveURL(regexp.MustCompile(`/admin/routes$`))
		assert.Locator(page.GetByRole(*playwright.AriaRoleHeading, playwright.PageGetByRoleOptions{Name: "Protocol Defaults"})).ToBeVisible()
		assert.Locator(page.GetByRole(*playwright.AriaRoleHeading, playwright.PageGetByRoleOptions{Name: "Model Routes"})).ToBeVisible()

		if err := page.GetByRole(*playwright.AriaRoleLink, playwright.PageGetByRoleOptions{Name: "Diagnostics"}).First().Click(); err != nil {
			t.Fatalf("click Diagnostics link error = %v", err)
		}
		assert.Page(page).ToHaveURL(regexp.MustCompile(`/admin/diagnostics$`))
		assert.Locator(page.GetByRole(*playwright.AriaRoleHeading, playwright.PageGetByRoleOptions{Name: "Diagnostics"})).ToBeVisible()
		assert.Locator(page.GetByText("Gateway Runtime")).ToBeVisible()
	})

	t.Run("live logs open a request detail drawer with the route plan", func(t *testing.T) {
		gatewayRequest, err := http.NewRequest(
			http.MethodPost,
			env.serverURL+"/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hello"}]}`),
		)
		if err != nil {
			t.Fatalf("build gateway request: %v", err)
		}
		gatewayRequest.Header.Set("Authorization", "Bearer "+env.gatewayKey)
		gatewayRequest.Header.Set("Content-Type", "application/json")
		gatewayRequest.Header.Set("X-Request-ID", "a1b2c3d4e5f6")
		gatewayResponse, err := env.client.Do(gatewayRequest)
		if err != nil {
			t.Fatalf("gateway request error = %v", err)
		}
		_, _ = io.Copy(io.Discard, gatewayResponse.Body)
		gatewayResponse.Body.Close()
		if gatewayResponse.StatusCode != http.StatusOK {
			t.Fatalf("gateway status = %d, want 200", gatewayResponse.StatusCode)
		}

		page := newPage(t)
		signIn(page)
		if _, err := page.Goto(env.serverURL + "/admin/logs"); err != nil {
			t.Fatalf("goto /admin/logs error = %v", err)
		}
		row := page.Locator("[data-log-row]").First()
		assert.Locator(row).ToBeVisible()
		trigger := page.Locator("[data-log-detail]").First()
		if err := trigger.Click(); err != nil {
			t.Fatalf("click View details error = %v", err)
		}
		detail := page.Locator("[data-log-detail-content]")
		assert.Locator(detail).ToBeVisible()
		detailText, err := detail.TextContent()
		if err != nil {
			t.Fatalf("read detail content error = %v", err)
		}
		for _, want := range []string{"gpt-4o", "openai", "Route plan", "Provider", "POST /v1/chat/completions"} {
			if !strings.Contains(detailText, want) {
				t.Errorf("detail drawer missing %q in %q", want, detailText)
			}
		}
		assert.Locator(page.Locator("#log-detail-drawer")).ToBeVisible()
		if err := page.Locator("[data-log-detail-dialog] [data-close-log-detail]").Click(); err != nil {
			t.Fatalf("close detail drawer error = %v", err)
		}
		hidden, err := page.Evaluate(`() => document.querySelector("#log-detail-drawer").classList.contains("hidden")`)
		if err != nil {
			t.Fatalf("check detail drawer hidden error = %v", err)
		}
		if hidden != true {
			t.Fatal("detail drawer did not close")
		}
	})

	t.Run("live logs stream new requests over SSE without reload", func(t *testing.T) {
		page := newPage(t)
		signIn(page)
		if _, err := page.Goto(env.serverURL + "/admin/logs"); err != nil {
			t.Fatalf("goto /admin/logs error = %v", err)
		}
		assert.Locator(page.Locator("[data-logs-page]")).ToBeVisible()

		gatewayRequest, err := http.NewRequest(
			http.MethodPost,
			env.serverURL+"/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4o-live-stream","messages":[{"role":"user","content":"hello"}]}`),
		)
		if err != nil {
			t.Fatalf("build gateway request: %v", err)
		}
		gatewayRequest.Header.Set("Authorization", "Bearer "+env.gatewayKey)
		gatewayRequest.Header.Set("Content-Type", "application/json")
		gatewayRequest.Header.Set("X-Request-ID", "c1c2c3c4c5c6")
		gatewayResponse, err := env.client.Do(gatewayRequest)
		if err != nil {
			t.Fatalf("gateway request error = %v", err)
		}
		_, _ = io.Copy(io.Discard, gatewayResponse.Body)
		gatewayResponse.Body.Close()
		if gatewayResponse.StatusCode != http.StatusOK {
			t.Fatalf("gateway status = %d, want 200", gatewayResponse.StatusCode)
		}
		assert.Locator(page.GetByText("gpt-4o-live-stream")).ToBeVisible()
	})

	t.Run("history archive lists persisted requests and opens archived details", func(t *testing.T) {
		gatewayRequest, err := http.NewRequest(
			http.MethodPost,
			env.serverURL+"/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4o-history-archive","messages":[{"role":"user","content":"hello"}]}`),
		)
		if err != nil {
			t.Fatalf("build gateway request: %v", err)
		}
		gatewayRequest.Header.Set("Authorization", "Bearer "+env.gatewayKey)
		gatewayRequest.Header.Set("Content-Type", "application/json")
		gatewayRequest.Header.Set("X-Request-ID", "d1d2d3d4d5d6")
		gatewayResponse, err := env.client.Do(gatewayRequest)
		if err != nil {
			t.Fatalf("gateway request error = %v", err)
		}
		_, _ = io.Copy(io.Discard, gatewayResponse.Body)
		gatewayResponse.Body.Close()
		if gatewayResponse.StatusCode != http.StatusOK {
			t.Fatalf("gateway status = %d, want 200", gatewayResponse.StatusCode)
		}

		page := newPage(t)
		signIn(page)
		archiveRow := page.Locator("[data-log-row]").Filter(playwright.LocatorFilterOptions{HasText: "gpt-4o-history-archive"}).First()
		found := false
		for attempt := 0; attempt < 30; attempt++ {
			if _, err := page.Goto(env.serverURL + "/admin/logs/history"); err != nil {
				t.Fatalf("goto /admin/logs/history error = %v", err)
			}
			count, err := archiveRow.Count()
			if err != nil {
				t.Fatalf("count archive row error = %v", err)
			}
			if count > 0 {
				found = true
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !found {
			t.Fatal("archived gateway request did not appear in /admin/logs/history")
		}
		assert.Locator(page.Locator("[data-logs-history]")).ToBeVisible()
		assert.Locator(page.GetByText("SQLite archive · 5,000 latest")).ToBeVisible()
		if err := archiveRow.Locator("[data-log-detail]").Click(); err != nil {
			t.Fatalf("click archived View details error = %v", err)
		}
		detail := page.Locator("[data-log-detail-content]")
		assert.Locator(detail).ToBeVisible()
		detailText, err := detail.TextContent()
		if err != nil {
			t.Fatalf("read archived detail error = %v", err)
		}
		if !strings.Contains(detailText, "gpt-4o-history-archive") {
			t.Fatalf("archived detail missing persisted model: %q", detailText)
		}
		if err := page.Locator("[data-log-detail-dialog] [data-close-log-detail]").Click(); err != nil {
			t.Fatalf("close archived detail drawer error = %v", err)
		}
	})

	t.Run("sign out returns to the login page", func(t *testing.T) {
		page := newPage(t)
		signIn(page)
		if err := page.GetByRole(*playwright.AriaRoleButton, playwright.PageGetByRoleOptions{Name: "Sign out"}).Click(); err != nil {
			t.Fatalf("click Sign out error = %v", err)
		}
		assert.Page(page).ToHaveURL(regexp.MustCompile(`/admin/login$`))
		if _, err := page.Goto(env.serverURL + "/admin"); err != nil {
			t.Fatalf("goto /admin error = %v", err)
		}
		assert.Page(page).ToHaveURL(regexp.MustCompile(`/admin/login$`))
	})
}
