package mitm

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

func renderMITM(t *testing.T, data model.MITMData) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Page(data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render mitm: %v", err)
	}
	return buf.String()
}

func TestMITMPageRendersToolsAndControls(t *testing.T) {
	html := renderMITM(t, model.MITMData{
		CSRF:        "csrf-token",
		Configured:  true,
		Running:     false,
		CertExists:  true,
		CertTrusted: false,
		ListenAddr:  "127.0.0.1:443",
		Tools: []model.MITMToolView{
			{ID: "antigravity", Name: "Antigravity", Description: "Google Antigravity IDE", Hosts: []string{"cloudcode-pa.googleapis.com"}, DNSActive: true, Aliases: []model.MITMAliasView{{Alias: "gemini-3.8-flash-medium", Target: "my-route"}}},
			{ID: "kiro", Name: "Kiro", Description: "AWS Kiro", DNSActive: false},
		},
		Routes: []model.RouteOption{{Model: "my-route", TargetSpec: "anthropic:claude"}},
	})
	for _, want := range []string{
		`>MITM Interception</h1>`,
		`127.0.0.1:443`,
		`Cert: ready`,
		`Trust: untrusted`,
		`Server: stopped`,
		`Start MITM Server`,
		`Trust Root CA`,
		`Download Root CA`,
		`Antigravity`,
		`gemini-3.8-flash-medium`,
		`my-route`,
		`Disable DNS`,
		`Enable DNS`,
		`hx-post="/admin/mitm/aliases/add"`,
		`<datalist id="route-model-options"`,
		`<option value="my-route">anthropic:claude</option>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("mitm page missing %q", want)
		}
	}
}

func TestMITMPageUnconfigured(t *testing.T) {
	html := renderMITM(t, model.MITMData{Configured: false})
	if !strings.Contains(html, "MITM subsystem is not configured.") {
		t.Error("missing unconfigured state")
	}
	if strings.Contains(html, "Start MITM Server") {
		t.Error("unconfigured MITM page must not render controls")
	}
}
