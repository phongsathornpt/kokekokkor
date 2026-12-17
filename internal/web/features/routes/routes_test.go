package routes

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

func renderRoutes(t *testing.T, data model.RoutesData) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Page(data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render routes: %v", err)
	}
	return buf.String()
}

func TestRoutesPageRendersDefaultsAndRoutes(t *testing.T) {
	html := renderRoutes(t, model.RoutesData{
		CSRF:     "csrf-token",
		Editable: true,
		Defaults: []model.DefaultView{{Protocol: "openai", ProviderID: "openai-primary"}},
		Routes: []model.RouteView{
			{Model: "portable", Targets: []string{"anthropic → claude", "gemini → gemini-2.5-pro"}, TargetSpec: "anthropic:claude, gemini:gemini-2.5-pro"},
		},
		Providers: []model.ProviderOption{{ID: "openai-primary", Protocol: "openai"}},
	})
	for _, want := range []string{
		`>Protocol Defaults</h1>`,
		`>Model Routes</h2>`,
		`<datalist id="provider-id-options"`,
		`<option value="openai-primary">openai</option>`,
		`hx-post="/admin/defaults"`,
		`hx-post="/admin/routes"`,
		`hx-post="/admin/routes/delete"`,
		`openai-primary`,
		`portable`,
		`Add route`,
		`provider[:model], ...`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("routes page missing %q", want)
		}
	}
}

func TestRoutesPageReadOnly(t *testing.T) {
	html := renderRoutes(t, model.RoutesData{
		CSRF:     "csrf-token",
		Editable: false,
		Defaults: []model.DefaultView{{Protocol: "openai"}},
	})
	if strings.Contains(html, `hx-post="/admin/defaults"`) || strings.Contains(html, `Add route`) {
		t.Error("read-only routes page must not render edit forms")
	}
	if !strings.Contains(html, "Catalog editing requires SQLite persistence.") {
		t.Error("missing read-only hint")
	}
}
