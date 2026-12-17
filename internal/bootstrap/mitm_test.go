package bootstrap

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"encoding/base64"
	"fmt"

	"github.com/phongsathornpt/kokekokkor/internal/config"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/credential"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/handler"
	"github.com/phongsathornpt/kokekokkor/internal/repository"
	"github.com/phongsathornpt/kokekokkor/internal/security/mitmcert"
	"github.com/phongsathornpt/kokekokkor/internal/security/secretbox"
)

func TestMITMServerEndToEndTLSAndRouting(t *testing.T) {
	// Upstream mock OpenAI provider.
	var upstreamModel string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), `"gpt-4o-mini"`) {
			upstreamModel = "gpt-4o-mini"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`))
	}))
	defer upstream.Close()

	// Pick a free ephemeral port on loopback for MITM TLS listener.
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe port: %v", err)
	}
	mitmAddr := probe.Addr().String()
	_ = probe.Close()

	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "kokekokkor.db")

	rawKey := make([]byte, 32)
	for i := range rawKey {
		rawKey[i] = byte(i + 1)
	}
	keysJSON := fmt.Sprintf(`{"v1":"%s"}`, base64.StdEncoding.EncodeToString(rawKey))
	t.Setenv("KOKEKOKKOR_CREDENTIAL_KEYS_JSON", keysJSON)
	t.Setenv("KOKEKOKKOR_CREDENTIAL_ACTIVE_KEY_VERSION", "v1")

	seedStore, err := repository.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("repository.Open: %v", err)
	}
	if err := seedStore.Replace(context.Background(), domaincatalog.Snapshot{
		Providers: []domaincatalog.Provider{
			{ID: "mock-openai", Protocol: provider.ProtocolOpenAI, BaseURL: upstream.URL, Enabled: true},
		},
		Defaults: map[provider.Protocol]string{provider.ProtocolOpenAI: "mock-openai"},
		Routes: map[string][]domaincatalog.RouteTarget{
			"copilot-route": {{ProviderID: "mock-openai", Model: "gpt-4o-mini"}},
		},
	}); err != nil {
		t.Fatalf("seed catalog: %v", err)
	}
	keyring, err := secretbox.NewKeyring("v1", map[string][]byte{"v1": rawKey})
	if err != nil {
		t.Fatalf("secretbox.NewKeyring: %v", err)
	}
	seedCredentials, err := seedStore.Credentials(context.Background(), keyring)
	if err != nil {
		t.Fatalf("seedStore.Credentials: %v", err)
	}
	if err := seedCredentials.Put(context.Background(), credential.Ref{ProviderID: "mock-openai", Kind: credential.KindAPIKey}, []byte("sk-test")); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	if err := seedStore.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}

	cfg := config.Config{
		HTTP:        config.HTTP{Addr: "127.0.0.1:0", ShutdownTimeout: 5 * time.Second},
		DatabaseDSN: dbPath,
		DataDir:     dataDir,
		MITM: config.MITM{
			Enabled:    false,
			ListenAddr: mitmAddr,
			DataDir:    dataDir,
		},
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app, err := New(cfg, logger)
	if err != nil {
		t.Fatalf("bootstrap.New: %v", err)
	}
	defer app.Close()

	ctx := context.Background()
	if err := app.mitmService.SetAliases(ctx, domainmitm.ToolCopilot, map[string]string{"gpt-4o": "copilot-route"}); err != nil {
		t.Fatalf("SetAliases: %v", err)
	}

	// Ensure Root CA and start the MITM TLS controller directly (without touching OS trust store).
	certs := mitmcert.NewManager(filepath.Join(dataDir, "mitm"))
	if _, err := certs.EnsureRootCA(); err != nil {
		t.Fatalf("EnsureRootCA: %v", err)
	}
	if err := app.mitmService.Start(ctx); err != nil {
		// Note: Start skips InstallCert when not admin, which is safe in tests.
		t.Fatalf("mitmService.Start: %v", err)
	}
	defer func() {
		// Stop controller directly so tests never mutate /etc/hosts.
		_ = app.mitmService.Stop(ctx)
	}()

	caPEM, err := os.ReadFile(certs.CertPath())
	if err != nil {
		t.Fatalf("read CA cert: %v", err)
	}
	block, _ := pem.Decode(caPEM)
	caCert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)

	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs:    pool,
				ServerName: "api.individual.githubcopilot.com",
			},
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, mitmAddr)
			},
		},
	}

	req, _ := http.NewRequest(http.MethodPost, "https://api.individual.githubcopilot.com/chat/completions",
		strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hello"}]}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("MITM TLS request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, body=%s", resp.StatusCode, string(body))
	}
	if upstreamModel != "gpt-4o-mini" {
		t.Fatalf("upstreamModel = %q, want gpt-4o-mini", upstreamModel)
	}

	// Ensure handler constructor is referenced cleanly.
	_ = handler.MITMOptions{}
}
