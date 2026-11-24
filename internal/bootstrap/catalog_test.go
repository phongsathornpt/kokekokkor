package bootstrap

import (
	"testing"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

func catalogFixture() domaincatalog.Snapshot {
	return domaincatalog.Snapshot{
		Providers: []domaincatalog.Provider{
			{ID: "primary", Protocol: provider.ProtocolOpenAI, BaseURL: "https://primary.example.com", Enabled: true},
			{ID: "anthropic", Protocol: provider.ProtocolAnthropic, BaseURL: "https://anthropic.example.com", Enabled: true},
		},
		Defaults: map[provider.Protocol]string{
			provider.ProtocolOpenAI:    "primary",
			provider.ProtocolAnthropic: "anthropic",
		},
		Routes: map[string][]domaincatalog.RouteTarget{
			"smart": {{ProviderID: "primary", Model: "gpt-primary"}},
		},
	}
}

func TestCatalogDivergenceEmpty(t *testing.T) {
	if diffs := catalogDivergence(catalogFixture(), catalogFixture()); len(diffs) != 0 {
		t.Fatalf("catalogDivergence() = %v, want empty", diffs)
	}
}

func TestCatalogDivergenceReportsDrift(t *testing.T) {
	configured := catalogFixture()
	persisted := catalogFixture()
	persisted.Providers[0].BaseURL = "https://changed.example.com"
	persisted.Defaults[provider.ProtocolOpenAI] = "other"
	persisted.Routes["smart"] = []domaincatalog.RouteTarget{{ProviderID: "primary", Model: "gpt-changed"}}

	diffs := catalogDivergence(configured, persisted)
	if len(diffs) != 3 {
		t.Fatalf("catalogDivergence() = %v, want 3 differences", diffs)
	}
}

func TestCatalogDivergenceReportsMissingProviders(t *testing.T) {
	configured := catalogFixture()
	persisted := catalogFixture()
	persisted.Providers = persisted.Providers[:1]
	delete(persisted.Defaults, provider.ProtocolAnthropic)

	diffs := catalogDivergence(configured, persisted)
	if len(diffs) == 0 {
		t.Fatal("catalogDivergence() = empty, want missing-provider differences")
	}
}
