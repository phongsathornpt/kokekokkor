package bootstrap

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/config"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/repository"
)

func clearOAuthEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"KOKEKOKKOR_OAUTH_PUBLIC_BASE_URL",
		"KOKEKOKKOR_OAUTH_GEMINI_CLIENT_ID",
		"KOKEKOKKOR_OAUTH_ANTIGRAVITY_CLIENT_ID",
		"KOKEKOKKOR_OAUTH_ANTIGRAVITY_CLIENT_SECRET",
		"KOKEKOKKOR_OAUTH_PROFILES_JSON",
	} {
		t.Setenv(name, "")
	}
}

func TestResolveOAuthRuntimeRegistersBuiltInDeviceProfileWithoutCallbackConfig(t *testing.T) {
	clearOAuthEnv(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := repository.Open(ctx, filepath.Join(dataDir, "kokekokkor.db"))
	if err != nil {
		t.Fatalf("repository.Open: %v", err)
	}
	defer store.Close()
	if err := store.Replace(ctx, domaincatalog.Snapshot{
		Providers: []domaincatalog.Provider{
			{ID: "opencode-go", Protocol: provider.ProtocolOpenAI, BaseURL: "https://opencode.ai/inference/go/openai/v1", Enabled: true},
		},
		Defaults: map[provider.Protocol]string{provider.ProtocolOpenAI: "opencode-go"},
	}); err != nil {
		t.Fatalf("seed catalog: %v", err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	runtime, err := resolveOAuthRuntime(ctx, config.Config{DataDir: dataDir}, store, logger)
	if err != nil {
		t.Fatalf("resolveOAuthRuntime: %v", err)
	}
	if runtime.handler != nil {
		t.Fatal("callback handler constructed without public base URL")
	}
	if runtime.device == nil || !runtime.device.Supports("opencode-go") {
		t.Fatal("built-in opencode-go device profile was not registered")
	}
	if len(runtime.providerIDs) != 1 || runtime.providerIDs[0] != "opencode-go" {
		t.Fatalf("providerIDs = %v, want [opencode-go]", runtime.providerIDs)
	}

	// A provider with no stored OAuth token must fall back to its API key without error.
	token, found, err := runtime.bearerTokens.BearerToken(ctx, "opencode-go")
	if err != nil || found || token != "" {
		t.Fatalf("missing token = (%q, %v, %v), want not found without error", token, found, err)
	}

	// Device login persists a token set that the runtime resolver then serves.
	if err := runtime.tokens.Put(ctx, "opencode-go", domainoauth.TokenSet{
		AccessToken: "access-1", RefreshToken: "refresh-1", ExpiresAt: time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatalf("persist token set: %v", err)
	}
	token, found, err = runtime.bearerTokens.BearerToken(ctx, "opencode-go")
	if err != nil || !found || token != "access-1" {
		t.Fatalf("stored token = (%q, %v, %v), want access-1", token, found, err)
	}
}

func TestResolveOAuthRuntimeSkipsDeviceProfileWithoutEncryptedStorage(t *testing.T) {
	clearOAuthEnv(t)
	ctx := context.Background()
	store, err := repository.Open(ctx, filepath.Join(t.TempDir(), "kokekokkor.db"))
	if err != nil {
		t.Fatalf("repository.Open: %v", err)
	}
	defer store.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	// No DataDir and no credential key env means encryption is unavailable.
	runtime, err := resolveOAuthRuntime(ctx, config.Config{}, store, logger)
	if err != nil {
		t.Fatalf("resolveOAuthRuntime: %v", err)
	}
	if runtime.device != nil || runtime.bearerTokens != nil || len(runtime.providerIDs) != 0 {
		t.Fatalf("OAuth runtime initialized without encrypted storage: %+v", runtime)
	}
}
