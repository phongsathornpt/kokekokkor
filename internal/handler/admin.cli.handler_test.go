package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

type stubCLIVerifier string

func (s stubCLIVerifier) Verify(candidate string) bool { return candidate == string(s) }

func TestCLIAdminHandlerLoopbackAndToken(t *testing.T) {
	h := NewCLIAdminHandler(CLIAdminConfig{
		Verifier: stubCLIVerifier("good-token"),
		Snapshot: domaincatalog.Snapshot{
			Providers: []domaincatalog.Provider{
				{ID: "openai", Protocol: provider.ProtocolOpenAI, BaseURL: "https://api.openai.com/v1", Enabled: true},
			},
			Defaults: map[provider.Protocol]string{provider.ProtocolOpenAI: "openai"},
			Routes:   map[string][]domaincatalog.RouteTarget{"gpt-4o": {{ProviderID: "openai"}}},
		},
		ListenAddr: "127.0.0.1:8080",
	})

	// Non-loopback remote addr must be rejected even with spoofed X-Forwarded-For and valid token.
	req := httptest.NewRequest(http.MethodGet, CLIAPIPrefix+"overview", nil)
	req.RemoteAddr = "203.0.113.5:54321"
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	req.Header.Set(CLITokenHeader, "good-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("non-loopback status = %d, want 401", rec.Code)
	}

	// Missing/wrong token from loopback must be rejected.
	req = httptest.NewRequest(http.MethodGet, CLIAPIPrefix+"overview", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set(CLITokenHeader, "bad-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad token status = %d, want 401", rec.Code)
	}

	// Valid IPv4 loopback + token succeeds.
	req = httptest.NewRequest(http.MethodGet, CLIAPIPrefix+"overview", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set(CLITokenHeader, "good-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("overview status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var overview dto.CLIOverview
	if err := json.Unmarshal(rec.Body.Bytes(), &overview); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if overview.ProviderCount != 1 || overview.RouteCount != 1 || overview.ListenAddr != "127.0.0.1:8080" {
		t.Fatalf("unexpected overview: %+v", overview)
	}

	// IPv6 loopback also succeeds.
	req = httptest.NewRequest(http.MethodGet, CLIAPIPrefix+"providers", nil)
	req.RemoteAddr = "[::1]:54321"
	req.Header.Set(CLITokenHeader, "good-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ipv6 providers status = %d, body = %s", rec.Code, rec.Body.String())
	}
}
