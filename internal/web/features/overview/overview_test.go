package overview

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

func renderOverview(t *testing.T, data model.OverviewData) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Page(data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render overview: %v", err)
	}
	return buf.String()
}

func TestOverviewPageRendersSummaryAndProviders(t *testing.T) {
	html := renderOverview(t, model.OverviewData{
		ProviderEnabled: 1,
		ProviderTotal:   2,
		KeyConfigured:   1,
		OAuthConnected:  0,
		DefaultSet:      1,
		DefaultTotal:    3,
		RouteTotal:      2,
		MITMConfigured:  true,
		MITMRunning:     true,
		MITMCertExists:  true,
		MITMCertTrusted: true,
		Providers: []model.ProviderView{
			{ID: "anthropic", Protocol: "anthropic", BaseURL: "https://api.anthropic.com", Enabled: true},
		},
		Defaults: []model.DefaultView{{Protocol: "openai", ProviderID: "openai-primary"}},
	})
	for _, want := range []string{
		"Control plane for model routing and local interception.",
		`data-provider-id="anthropic"`,
		"https://api.anthropic.com",
		"Upstream availability and fallback readiness.",
		"API keys",
		"OAuth",
		"2 model routes",
		"Manage Providers",
		"MITM",
		"Active",
		"CA trusted",
		"openai-primary",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("overview page missing %q", want)
		}
	}
}

func TestOverviewPageShowsEmptyProviderState(t *testing.T) {
	html := renderOverview(t, model.OverviewData{})
	for _, want := range []string{"No providers configured yet.", "MITM"} {
		if !strings.Contains(html, want) {
			t.Errorf("empty overview missing %q", want)
		}
	}
}
