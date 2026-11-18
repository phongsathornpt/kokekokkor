package routing

import (
	"context"
	"errors"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

func testTargets() []provider.Target {
	return []provider.Target{
		{ID: "primary", Protocol: provider.ProtocolOpenAI, BaseURL: "https://primary.example.com"},
		{ID: "backup", Protocol: provider.ProtocolOpenAI, BaseURL: "https://backup.example.com"},
	}
}

func TestTableResolveAliasAndFallbackOrder(t *testing.T) {
	router, err := NewProtocolTable(testTargets(), map[provider.Protocol]string{
		provider.ProtocolOpenAI: "primary",
	}, map[string][]RouteTarget{
		"smart": {
			{ProviderID: "primary", Model: "gpt-primary"},
			{ProviderID: "backup", Model: "gpt-backup"},
		},
	})
	if err != nil {
		t.Fatalf("NewProtocolTable() error = %v", err)
	}

	plan, err := router.Resolve(context.Background(), Request{Protocol: provider.ProtocolOpenAI, Model: "smart"})
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if plan.RequestedModel != "smart" {
		t.Fatalf("RequestedModel = %q, want smart", plan.RequestedModel)
	}
	if len(plan.Attempts) != 2 {
		t.Fatalf("len(Attempts) = %d, want 2", len(plan.Attempts))
	}
	if plan.Attempts[0].Target.ID != "primary" || plan.Attempts[0].Model != "gpt-primary" {
		t.Fatalf("first attempt = %#v", plan.Attempts[0])
	}
	if plan.Attempts[1].Target.ID != "backup" || plan.Attempts[1].Model != "gpt-backup" {
		t.Fatalf("second attempt = %#v", plan.Attempts[1])
	}
}

func TestTableRouteTargetDefaultsToRequestedModel(t *testing.T) {
	router, err := NewProtocolTable([]provider.Target{
		{ID: "fast", Protocol: provider.ProtocolOpenAI, BaseURL: "https://fast.example.com"},
	}, nil, map[string][]RouteTarget{
		"gpt-fast": {{ProviderID: "fast"}},
	})
	if err != nil {
		t.Fatalf("NewProtocolTable() error = %v", err)
	}

	plan, err := router.Resolve(context.Background(), Request{Model: "gpt-fast"})
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if len(plan.Attempts) != 1 || plan.Attempts[0].Model != "gpt-fast" {
		t.Fatalf("Resolve() = %#v", plan)
	}
}

func TestTableResolveDefaultProvider(t *testing.T) {
	router, err := NewProtocolTable([]provider.Target{
		{ID: "primary", Protocol: provider.ProtocolOpenAI, BaseURL: "https://primary.example.com"},
	}, map[provider.Protocol]string{
		provider.ProtocolOpenAI: "primary",
	}, nil)
	if err != nil {
		t.Fatalf("NewProtocolTable() error = %v", err)
	}

	plan, err := router.Resolve(context.Background(), Request{Model: "unknown-model"})
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if len(plan.Attempts) != 1 || plan.Attempts[0].Target.ID != "primary" || plan.Attempts[0].Model != "unknown-model" {
		t.Fatalf("Resolve() = %#v", plan)
	}
	if !router.Ready() {
		t.Fatal("Ready() = false, want true")
	}
}

func TestTableNoFallbackForUnmatchedModel(t *testing.T) {
	router, err := NewProtocolTable([]provider.Target{
		{ID: "fast", Protocol: provider.ProtocolOpenAI, BaseURL: "https://fast.example.com"},
	}, nil, map[string][]RouteTarget{
		"gpt-fast": {{ProviderID: "fast"}},
	})
	if err != nil {
		t.Fatalf("NewProtocolTable() error = %v", err)
	}

	_, err = router.Resolve(context.Background(), Request{Model: "unknown-model"})
	if !errors.Is(err, ErrNoRoute) {
		t.Fatalf("Resolve() error = %v, want ErrNoRoute", err)
	}
	if !router.Ready() {
		t.Fatal("Ready() = false, want true because an exact route exists")
	}
}

func TestTableRejectsUnknownProviderAndEmptyRoute(t *testing.T) {
	t.Run("unknown provider", func(t *testing.T) {
		_, err := NewProtocolTable([]provider.Target{
			{ID: "primary", Protocol: provider.ProtocolOpenAI, BaseURL: "https://primary.example.com"},
		}, map[provider.Protocol]string{
			provider.ProtocolOpenAI: "primary",
		}, map[string][]RouteTarget{
			"smart": {{ProviderID: "missing"}},
		})
		if !errors.Is(err, ErrUnknownProvider) {
			t.Fatalf("NewProtocolTable() error = %v, want ErrUnknownProvider", err)
		}
	})

	t.Run("empty route", func(t *testing.T) {
		_, err := NewProtocolTable([]provider.Target{
			{ID: "primary", Protocol: provider.ProtocolOpenAI, BaseURL: "https://primary.example.com"},
		}, map[provider.Protocol]string{
			provider.ProtocolOpenAI: "primary",
		}, map[string][]RouteTarget{"smart": {}})
		if !errors.Is(err, ErrInvalidRoute) {
			t.Fatalf("NewProtocolTable() error = %v, want ErrInvalidRoute", err)
		}
	})
}

func TestTableResolveSkipsUnknownTargets(t *testing.T) {
	router, err := NewProtocolTable(testTargets(), map[provider.Protocol]string{
		provider.ProtocolOpenAI: "primary",
	}, map[string][]RouteTarget{
		"smart": {
			{ProviderID: "primary", Model: "gpt-primary"},
			{ProviderID: "backup", Model: "gpt-backup"},
		},
	})
	if err != nil {
		t.Fatalf("NewProtocolTable() error = %v", err)
	}
	// Simulate runtime drift: a provider removed after the snapshot was
	// validated (e.g. direct snapshot construction or a future partial-apply
	// path). Resolve must degrade to the surviving targets, not fail the
	// whole route.
	drifted := router.snapshot.Load()
	drifted.modelRoutes["smart"] = []RouteTarget{
		{ProviderID: "primary", Model: "gpt-primary"},
		{ProviderID: "missing", Model: "gpt-missing"},
		{ProviderID: "backup", Model: "gpt-backup"},
	}
	drifted.modelRoutes["dead"] = []RouteTarget{
		{ProviderID: "missing", Model: "gpt-missing"},
	}

	plan, err := router.Resolve(context.Background(), Request{Model: "smart"})
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if len(plan.Attempts) != 2 {
		t.Fatalf("len(Attempts) = %d, want 2", len(plan.Attempts))
	}
	if plan.Attempts[0].Target.ID != "primary" || plan.Attempts[1].Target.ID != "backup" {
		t.Fatalf("Resolve() = %#v, want primary then backup", plan)
	}

	if _, err := router.Resolve(context.Background(), Request{Model: "dead"}); !errors.Is(err, ErrUnknownProvider) {
		t.Fatalf("Resolve() error = %v, want ErrUnknownProvider", err)
	}
}

func TestTableGeminiProtocolDefault(t *testing.T) {
	router, err := NewProtocolTable([]provider.Target{
		{ID: "gemini", Protocol: provider.ProtocolGemini, BaseURL: "https://generativelanguage.googleapis.com"},
	}, map[provider.Protocol]string{
		provider.ProtocolGemini: "gemini",
	}, nil)
	if err != nil {
		t.Fatalf("NewProtocolTable() error = %v", err)
	}

	plan, err := router.Resolve(context.Background(), Request{Protocol: provider.ProtocolGemini, Model: "gemini-test"})
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if len(plan.Attempts) != 1 || plan.Attempts[0].Target.ID != "gemini" || plan.Attempts[0].Target.Protocol != provider.ProtocolGemini {
		t.Fatalf("plan = %#v", plan)
	}
}

func TestTableResolveDefaultMissingProvider(t *testing.T) {
	router, err := NewProtocolTable(testTargets(), map[provider.Protocol]string{
		provider.ProtocolOpenAI: "primary",
	}, nil)
	if err != nil {
		t.Fatalf("NewProtocolTable() error = %v", err)
	}
	router.snapshot.Load().defaultProviderIDs[provider.ProtocolAnthropic] = "missing"
	if _, err := router.Resolve(context.Background(), Request{Protocol: provider.ProtocolAnthropic, Model: "m"}); !errors.Is(err, ErrUnknownProvider) {
		t.Fatalf("Resolve() error = %v, want ErrUnknownProvider", err)
	}
}
