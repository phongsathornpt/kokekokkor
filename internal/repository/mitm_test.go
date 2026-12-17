package repository

import (
	"context"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
)

func TestStoreMITMPersistence(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	err = store.SetMITMAliases(ctx, mitm.ToolAntigravity, map[string]string{
		"gemini-3.8-flash-medium": "openai/gpt-4o",
		"empty-target":            "   ",
	})
	if err != nil {
		t.Fatalf("SetMITMAliases: %v", err)
	}

	aliases, err := store.LoadMITMAliases(ctx)
	if err != nil {
		t.Fatalf("LoadMITMAliases: %v", err)
	}
	if got := aliases[mitm.ToolAntigravity]["gemini-3.8-flash-medium"]; got != "openai/gpt-4o" {
		t.Fatalf("alias = %q, want openai/gpt-4o", got)
	}
	if _, ok := aliases[mitm.ToolAntigravity]["empty-target"]; ok {
		t.Fatal("expected blank target alias to be skipped")
	}

	if err := store.SetMITMDNS(ctx, mitm.ToolCopilot, true); err != nil {
		t.Fatalf("SetMITMDNS: %v", err)
	}
	dns, err := store.LoadMITMDNS(ctx)
	if err != nil {
		t.Fatalf("LoadMITMDNS: %v", err)
	}
	if !dns[mitm.ToolCopilot] {
		t.Fatal("expected copilot DNS state to be true")
	}
}
