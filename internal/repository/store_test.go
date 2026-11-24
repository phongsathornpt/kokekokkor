package repository

import (
	"context"
	"testing"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func testSnapshot() domaincatalog.Snapshot {
	return domaincatalog.Snapshot{
		Providers: []domaincatalog.Provider{
			{ID: "openai-main", Protocol: provider.ProtocolOpenAI, BaseURL: "https://api.openai.example", Enabled: true},
			{ID: "anthropic-main", Protocol: provider.ProtocolAnthropic, BaseURL: "https://api.anthropic.example", Enabled: true},
		},
		Defaults: map[provider.Protocol]string{
			provider.ProtocolOpenAI:    "openai-main",
			provider.ProtocolAnthropic: "anthropic-main",
		},
		Routes: map[string][]domaincatalog.RouteTarget{
			"smart": {
				{ProviderID: "openai-main", Model: "gpt-upstream"},
				{ProviderID: "anthropic-main", Model: "claude-upstream"},
			},
		},
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := store.migrate(ctx); err != nil {
			t.Fatalf("migrate pass %d: %v", i, err)
		}
	}
}

func TestLoadEmptyStoreReturnsEmptySnapshot(t *testing.T) {
	store := openTestStore(t)
	snapshot, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(snapshot.Providers) != 0 || len(snapshot.Defaults) != 0 || len(snapshot.Routes) != 0 {
		t.Fatalf("Load on empty store = %+v, want all empty", snapshot)
	}
	if snapshot.Defaults == nil || snapshot.Routes == nil {
		t.Fatal("Load returned nil maps; callers mutate them")
	}
}

func TestReplaceLoadRoundTrip(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	want := testSnapshot()
	if err := store.Replace(ctx, want); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	got, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(got.Providers) != len(want.Providers) {
		t.Fatalf("providers = %d, want %d", len(got.Providers), len(want.Providers))
	}
	// Load orders providers by ID, so compare as a set rather than by position.
	loaded := make(map[string]domaincatalog.Provider, len(got.Providers))
	for _, item := range got.Providers {
		loaded[item.ID] = item
	}
	for _, expected := range want.Providers {
		if loaded[expected.ID] != expected {
			t.Errorf("provider %q = %+v, want %+v", expected.ID, loaded[expected.ID], expected)
		}
	}
	for name, providerID := range want.Defaults {
		if got.Defaults[name] != providerID {
			t.Errorf("default[%s] = %q, want %q", name, got.Defaults[name], providerID)
		}
	}
	targets := got.Routes["smart"]
	if len(targets) != 2 {
		t.Fatalf("route smart targets = %d, want 2", len(targets))
	}
	if targets[0] != want.Routes["smart"][0] || targets[1] != want.Routes["smart"][1] {
		t.Errorf("route smart = %+v, want %+v", targets, want.Routes["smart"])
	}
}

func TestReplaceDeletesStaleProvidersDefaultsAndRoutes(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if err := store.Replace(ctx, testSnapshot()); err != nil {
		t.Fatalf("Replace initial: %v", err)
	}
	pruned := domaincatalog.Snapshot{
		Providers: []domaincatalog.Provider{
			{ID: "openai-main", Protocol: provider.ProtocolOpenAI, BaseURL: "https://api.openai.example/v2", Enabled: true},
		},
		Defaults: map[provider.Protocol]string{
			provider.ProtocolOpenAI: "openai-main",
		},
		Routes: map[string][]domaincatalog.RouteTarget{},
	}
	if err := store.Replace(ctx, pruned); err != nil {
		t.Fatalf("Replace pruned: %v", err)
	}
	got, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(got.Providers) != 1 || got.Providers[0].ID != "openai-main" {
		t.Fatalf("providers = %+v, want only openai-main", got.Providers)
	}
	if got.Providers[0].BaseURL != "https://api.openai.example/v2" {
		t.Errorf("base URL = %q, want updated", got.Providers[0].BaseURL)
	}
	if _, ok := got.Defaults[provider.ProtocolAnthropic]; ok {
		t.Error("stale anthropic default survived the replace")
	}
	if len(got.Routes) != 0 {
		t.Errorf("routes = %+v, want none", got.Routes)
	}
}

func TestReplaceWithNoProvidersClearsEverything(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if err := store.Replace(ctx, testSnapshot()); err != nil {
		t.Fatalf("Replace initial: %v", err)
	}
	empty := domaincatalog.Snapshot{
		Defaults: map[provider.Protocol]string{},
		Routes:   map[string][]domaincatalog.RouteTarget{},
	}
	if err := store.Replace(ctx, empty); err != nil {
		t.Fatalf("Replace empty: %v", err)
	}
	got, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(got.Providers) != 0 || len(got.Defaults) != 0 || len(got.Routes) != 0 {
		t.Fatalf("after clearing = %+v, want empty", got)
	}
}

func TestReplaceRejectsInvalidSnapshot(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	invalid := domaincatalog.Snapshot{
		Providers: []domaincatalog.Provider{
			{ID: "openai-main", Protocol: provider.ProtocolOpenAI, BaseURL: "https://api.openai.example", Enabled: true},
		},
		Defaults: map[provider.Protocol]string{},
		Routes: map[string][]domaincatalog.RouteTarget{
			"dangling": {{ProviderID: "missing"}},
		},
	}
	if err := store.Replace(ctx, invalid); err == nil {
		t.Fatal("Replace accepted a route referencing an unknown provider")
	}
}

func TestProviderDeleteCascadesToDefaultsAndRoutes(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if err := store.Replace(ctx, testSnapshot()); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `DELETE FROM providers WHERE id = ?`, "anthropic-main"); err != nil {
		t.Fatalf("delete provider: %v", err)
	}
	var defaults int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM protocol_defaults WHERE provider_id = ?`, "anthropic-main").Scan(&defaults); err != nil {
		t.Fatalf("count defaults: %v", err)
	}
	if defaults != 0 {
		t.Errorf("protocol_defaults rows = %d, want 0 (FK cascade)", defaults)
	}
	var routes int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_routes WHERE provider_id = ?`, "anthropic-main").Scan(&routes); err != nil {
		t.Fatalf("count routes: %v", err)
	}
	if routes != 0 {
		t.Errorf("model_routes rows = %d, want 0 (FK cascade)", routes)
	}
}
