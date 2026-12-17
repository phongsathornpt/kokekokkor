package e2e_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/bootstrap"
	"github.com/phongsathornpt/kokekokkor/internal/config"
	sqlitestore "github.com/phongsathornpt/kokekokkor/internal/repository"
)

// The admin UI is the only setup path: providers, credentials, defaults, and
// routes entered there persist in SQLite and survive a restart.
func TestE2E_AdminCatalogPersistsAcrossRestart(t *testing.T) {
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer upstream-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"invalid auth"}}`)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"chatcmpl-restart","object":"chat.completion","created":1700000000,"model":"seed-model","choices":[{"index":0,"message":{"role":"assistant","content":"persisted"},"finish_reason":"stop"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(mockUpstream.Close)

	dbPath := filepath.Join(t.TempDir(), "catalog_restart.db")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	rawKey := make([]byte, 32)
	for i := range rawKey {
		rawKey[i] = byte(i + 1)
	}
	keysJSON := fmt.Sprintf(`{"v1":"%s"}`, base64.StdEncoding.EncodeToString(rawKey))
	t.Setenv("KOKEKOKKOR_CREDENTIAL_KEYS_JSON", keysJSON)
	t.Setenv("KOKEKOKKOR_CREDENTIAL_ACTIVE_KEY_VERSION", "v1")
	t.Setenv("KOKEKOKKOR_ADMIN_PASSWORD", "admin-test-password")

	firstCfg := config.Config{
		HTTP:          config.HTTP{Addr: "127.0.0.1:0", ShutdownTimeout: 15 * time.Second},
		GatewayAPIKey: "gateway-test-secret",
		DatabaseDSN:   dbPath,
	}
	first, err := bootstrap.New(firstCfg, logger)
	if err != nil {
		t.Fatalf("bootstrap.New() error = %v", err)
	}
	firstListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen() error = %v", err)
	}
	firstCtx, firstCancel := context.WithCancel(context.Background())
	defer firstCancel()
	go func() { _ = first.RunListener(firstCtx, firstListener) }()
	firstURL := "http://" + firstListener.Addr().String()
	waitLive(t, firstURL)

	admin := newAdminTestClient(t, firstURL, "admin-test-password")
	admin.createProvider(t, "seed-provider", "openai", mockUpstream.URL, "upstream-secret")
	admin.setDefault(t, "openai", "seed-provider")
	admin.setRoute(t, "seed-alias", "seed-provider:seed-model")
	waitHealthy(t, firstURL)

	stored, err := sqlitestore.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("sqlite open error = %v", err)
	}
	snapshot, err := stored.Load(context.Background())
	if err != nil {
		t.Fatalf("sqlite load error = %v", err)
	}
	if len(snapshot.Providers) != 1 || snapshot.Providers[0].ID != "seed-provider" {
		t.Fatalf("persisted providers = %#v, want single seed-provider", snapshot.Providers)
	}
	if snapshot.Defaults["openai"] != "seed-provider" {
		t.Fatalf("persisted openai default = %q, want seed-provider", snapshot.Defaults["openai"])
	}
	if len(snapshot.Routes["seed-alias"]) != 1 || snapshot.Routes["seed-alias"][0].Model != "seed-model" {
		t.Fatalf("persisted seed-alias route = %#v", snapshot.Routes["seed-alias"])
	}
	if err := stored.Close(); err != nil {
		t.Fatalf("sqlite close error = %v", err)
	}
	firstCancel()
	if err := first.Close(); err != nil {
		t.Fatalf("first app close error = %v", err)
	}

	restart := config.Config{
		HTTP:          config.HTTP{Addr: "127.0.0.1:0", ShutdownTimeout: 15 * time.Second},
		GatewayAPIKey: "gateway-test-secret",
		DatabaseDSN:   dbPath,
	}
	second, err := bootstrap.New(restart, logger)
	if err != nil {
		t.Fatalf("restart bootstrap.New() error = %v", err)
	}
	secondListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen() error = %v", err)
	}
	secondCtx, secondCancel := context.WithCancel(context.Background())
	defer secondCancel()
	defer func() { _ = second.Close() }()
	go func() { _ = second.RunListener(secondCtx, secondListener) }()
	serverURL := "http://" + secondListener.Addr().String()
	waitHealthy(t, serverURL)

	body := `{"model":"seed-alias","messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, serverURL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request error = %v", err)
	}
	req.Header.Set("Authorization", "Bearer gateway-test-secret")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("chat completions via persisted catalog error = %v", err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response error = %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, string(payload))
	}
	if !strings.Contains(string(payload), "persisted") {
		t.Fatalf("response body missing persisted marker: %s", string(payload))
	}
}

func waitLive(t *testing.T, serverURL string) {
	t.Helper()
	waitForStatus(t, serverURL+"/health/live", http.StatusOK)
}

func waitHealthy(t *testing.T, serverURL string) {
	t.Helper()
	waitForStatus(t, serverURL+"/health/ready", http.StatusOK)
}

func waitForStatus(t *testing.T, target string, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get(target)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == want {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s to return %d", target, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
