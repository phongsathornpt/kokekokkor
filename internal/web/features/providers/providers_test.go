package providers

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

func renderProviders(t *testing.T, data model.ProvidersData) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Page(data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render providers: %v", err)
	}
	return buf.String()
}

func TestProvidersPageRendersEditableCards(t *testing.T) {
	html := renderProviders(t, model.ProvidersData{
		CSRF:               "csrf-token",
		Editable:           true,
		CredentialEditable: true,
		Providers: []model.ProviderView{
			{ID: "anthropic", Protocol: "anthropic", BaseURL: "https://api.anthropic.com", Enabled: true, APIKey: true},
			{ID: "openai-primary", Protocol: "openai", BaseURL: "https://api.openai.com", Enabled: false},
		},
	})
	for _, want := range []string{
		`<h1 class="mt-2 text-2xl font-semibold tracking-tight text-[var(--ctp-text)]">Providers</h1>`,
		`data-filter-search="providers"`,
		`data-filter-protocol="openai"`,
		`data-filter-status`,
		`data-open-add-provider`,
		`id="add-provider-panel"`,
		`data-provider-drawer`,
		`data-provider-drawer-dialog`,
		`aria-modal="true"`,
		`max-w-[36rem]`,
		`data-close-provider-drawer`,
		`data-provider-id="anthropic"`,
		`data-editor-row="anthropic"`,
		`hx-post="/admin/providers/update"`,
		`name="csrf_token" value="csrf-token"`,
		`aria-label="base URL"`,
		`Save provider`,
		`Delete provider`,
		`Add provider`,
		`Save key`,
		`Remove API key`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("providers page missing %q", want)
		}
	}
	if !strings.Contains(html, `<table`) || !strings.Contains(html, `data-provider-row="anthropic"`) {
		t.Error("providers page should render the providers table row")
	}
	if strings.Contains(html, `data-editor-row="anthropic"><td`) || strings.Contains(html, `<tr id="provider-editor-anthropic"`) {
		t.Error("provider editor should live in the drawer panel, not as a table row")
	}
	if strings.Contains(html, `selected="false"`) {
		t.Error("boolean attributes must be omitted when false, not rendered as selected=false")
	}
	if !regexp.MustCompile(`(?s)<option value="anthropic"[^>]*selected`).MatchString(html) {
		t.Error("anthropic protocol option should be selected")
	}
	if !regexp.MustCompile(`(?s)<option value="true"[^>]*selected`).MatchString(html) {
		t.Error("enabled state option should be selected for anthropic")
	}
}

func TestProvidersPageOmitsEditableFormsWhenReadOnly(t *testing.T) {
	html := renderProviders(t, model.ProvidersData{
		CSRF:     "csrf-token",
		Editable: false,
		Providers: []model.ProviderView{
			{ID: "anthropic", Protocol: "anthropic", BaseURL: "https://api.anthropic.com", Enabled: true},
		},
	})
	if strings.Contains(html, `hx-post="/admin/providers/update"`) {
		t.Error("read-only providers page must not render update forms")
	}
	if strings.Contains(html, `Add provider`) {
		t.Error("read-only providers page must not render add-provider panel")
	}
	if strings.Contains(html, `data-provider-drawer`) {
		t.Error("read-only providers page must not render editable drawer")
	}
	if !strings.Contains(html, `data-provider-id="anthropic"`) {
		t.Error("provider card missing")
	}
}
