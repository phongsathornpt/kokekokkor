package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
)

func TestOpenCodeGoProfileDefaults(t *testing.T) {
	profile := OpenCodeGoProfile()
	if profile.ID != "opencode-go" {
		t.Fatalf("ID = %q, want opencode-go", profile.ID)
	}
	if profile.EffectiveFlow() != domainoauth.FlowDeviceCode {
		t.Fatalf("Flow = %q, want device_code", profile.EffectiveFlow())
	}
	if profile.ClientID != OpenCodeGoClientID || !profile.DeviceScopeOrg {
		t.Fatalf("profile = %+v", profile)
	}
	if profile.DeviceCodeURL != OpenCodeGoDeviceCodeURL || profile.TokenURL != OpenCodeGoTokenURL {
		t.Fatalf("endpoints = %q / %q", profile.DeviceCodeURL, profile.TokenURL)
	}
	if profile.RefreshLead != 5*time.Minute || profile.UserAgent != OpenCodeGoUserAgent {
		t.Fatalf("refresh lead/user agent = %s / %q", profile.RefreshLead, profile.UserAgent)
	}
	if err := profile.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if profile.AuthorizationURL != "" {
		t.Fatalf("device profile unexpectedly has AuthorizationURL %q", profile.AuthorizationURL)
	}
}

func TestOpenCodeDeviceClientDeviceFlowAndEnrichment(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != OpenCodeGoUserAgent {
			t.Errorf("%s User-Agent = %q", r.URL.Path, r.Header.Get("User-Agent"))
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/device/code":
			var body struct {
				ClientID         string `json:"client_id"`
				SupportsOrgScope bool   `json:"supports_org_scope"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode device code request: %v", err)
			}
			if body.ClientID != "opencode-cli" || !body.SupportsOrgScope {
				t.Errorf("device code request = %+v", body)
			}
			_, _ = io.WriteString(w, `{"device_code":"dev-secret","user_code":"ABCD-EFGH","verification_uri":"https://opencode.ai/console/device","verification_uri_complete":"https://opencode.ai/console/device?code=ABCD-EFGH","expires_in":600,"interval":5}`)
		case "/device/token":
			var body struct {
				GrantType  string `json:"grant_type"`
				DeviceCode string `json:"device_code"`
				ClientID   string `json:"client_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode token request: %v", err)
			}
			if body.GrantType != "urn:ietf:params:oauth:grant-type:device_code" || body.DeviceCode != "dev-secret" || body.ClientID != "opencode-cli" {
				t.Errorf("token request = %+v", body)
			}
			if polls.Add(1) == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"authorization_pending"}`)
				return
			}
			_, _ = io.WriteString(w, `{"access_token":"at-new","refresh_token":"rt-new","token_type":"Bearer","scope":"openid","expires_in":3600}`)
		case "/console/api/user":
			if r.Header.Get("Authorization") != "Bearer at-new" {
				t.Errorf("user endpoint Authorization = %q", r.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, `{"email":"operator@example.com"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	client := NewOpenCodeDeviceClient(srv.Client())
	client.now = func() time.Time { return now }
	provider := OpenCodeGoProfile()
	provider.DeviceCodeURL = srv.URL + "/device/code"
	provider.TokenURL = srv.URL + "/device/token"

	code, err := client.RequestDeviceCode(context.Background(), provider)
	if err != nil {
		t.Fatalf("RequestDeviceCode: %v", err)
	}
	if code.DeviceCode != "dev-secret" || code.UserCode != "ABCD-EFGH" {
		t.Fatalf("code = %+v", code)
	}
	if code.ExpiresIn != 600*time.Second || code.Interval != 5*time.Second {
		t.Fatalf("expires/interval = %s / %s", code.ExpiresIn, code.Interval)
	}
	if code.VerificationURIComplete != "https://opencode.ai/console/device?code=ABCD-EFGH" {
		t.Fatalf("VerificationURIComplete = %q", code.VerificationURIComplete)
	}

	pending, err := client.PollDeviceToken(context.Background(), provider, code.DeviceCode)
	if err != nil {
		t.Fatalf("first PollDeviceToken: %v", err)
	}
	if pending.Status != domainoauth.DeviceTokenPending {
		t.Fatalf("first poll status = %q, want pending", pending.Status)
	}

	success, err := client.PollDeviceToken(context.Background(), provider, code.DeviceCode)
	if err != nil {
		t.Fatalf("second PollDeviceToken: %v", err)
	}
	if success.Status != domainoauth.DeviceTokenSuccess {
		t.Fatalf("second poll = %+v", success)
	}
	if success.TokenSet.AccessToken != "at-new" || success.TokenSet.RefreshToken != "rt-new" || success.TokenSet.Email != "operator@example.com" {
		t.Fatalf("token set = %+v", success.TokenSet)
	}
	if !success.TokenSet.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("ExpiresAt = %s, want %s", success.TokenSet.ExpiresAt, now.Add(time.Hour))
	}
}

func TestOpenCodeDeviceClientClassifiesDeviceErrors(t *testing.T) {
	responses := []struct {
		status int
		body   string
	}{
		{http.StatusBadRequest, `{"error":"slow_down"}`},
		{http.StatusBadRequest, `{"error":"access_denied"}`},
		{http.StatusBadRequest, `{"error":"expired_token"}`},
		{http.StatusBadGateway, `upstream unavailable`},
		{http.StatusBadRequest, `{"error":"unexpected error with spaces"}`},
	}
	var index atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/console/api/user" {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		position := int(index.Add(1)) - 1
		if position >= len(responses) {
			position = len(responses) - 1
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(responses[position].status)
		_, _ = io.WriteString(w, responses[position].body)
	}))
	defer srv.Close()
	client := NewOpenCodeDeviceClient(srv.Client())
	provider := OpenCodeGoProfile()
	provider.TokenURL = srv.URL + "/device/token"

	for i, want := range []domainoauth.DeviceTokenStatus{
		domainoauth.DeviceTokenSlowDown,
		domainoauth.DeviceTokenError,
		domainoauth.DeviceTokenError,
		domainoauth.DeviceTokenTransient,
		domainoauth.DeviceTokenError,
	} {
		result, err := client.PollDeviceToken(context.Background(), provider, "device-secret")
		if err != nil {
			t.Fatalf("poll %d: %v", i, err)
		}
		if result.Status != want {
			t.Fatalf("poll %d status = %q, want %q", i, result.Status, want)
		}
		if i == 2 && result.ErrorCode != "expired_token" {
			t.Fatalf("poll %d error code = %q", i, result.ErrorCode)
		}
		if i == 4 && result.ErrorCode != "device_login_failed" {
			t.Fatalf("poll %d unsafe error code = %q", i, result.ErrorCode)
		}
	}
}

func TestOpenCodeDeviceClientRejectsOversizedResponse(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"device_code":"`+strings.Repeat("a", maxDeviceResponseBytes+8)+`"}`)
	}))
	defer srv.Close()
	client := NewOpenCodeDeviceClient(srv.Client())
	provider := OpenCodeGoProfile()
	provider.DeviceCodeURL = srv.URL + "/device/code"
	if _, err := client.RequestDeviceCode(context.Background(), provider); err == nil {
		t.Fatal("oversized device response accepted")
	}
}

func TestExchangerRefreshDeviceUsesJSONAndRotatesTokens(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/token" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Fatalf("Content-Type = %q, want application/json", got)
		}
		if got := r.Header.Get("User-Agent"); got != OpenCodeGoUserAgent {
			t.Fatalf("User-Agent = %q", got)
		}
		var body struct {
			GrantType    string `json:"grant_type"`
			RefreshToken string `json:"refresh_token"`
			ClientID     string `json:"client_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode refresh body: %v", err)
		}
		if body.GrantType != "refresh_token" || body.RefreshToken != "rt-old" || body.ClientID != "opencode-cli" {
			t.Fatalf("refresh body = %+v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"at-new","refresh_token":"rt-new","token_type":"Bearer","expires_in":3600}`)
	}))
	defer srv.Close()
	provider := OpenCodeGoProfile()
	provider.TokenURL = srv.URL + "/token"
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	exchanger := NewExchanger(srv.Client())
	exchanger.now = func() time.Time { return now }
	refreshed, err := exchanger.Refresh(context.Background(), provider, domainoauth.TokenSet{
		AccessToken: "at-old", RefreshToken: "rt-old", Email: "old@example.com", ProjectID: "project-1",
	})
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if refreshed.AccessToken != "at-new" || refreshed.RefreshToken != "rt-new" {
		t.Fatalf("rotated tokens = %+v", refreshed)
	}
	if refreshed.Email != "old@example.com" || refreshed.ProjectID != "project-1" {
		t.Fatalf("preserved metadata = %+v", refreshed)
	}
	if !refreshed.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("ExpiresAt = %s", refreshed.ExpiresAt)
	}
}

func TestExchangerRefreshDeviceClassifiesInvalidGrant(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"refresh token revoked"}`)
	}))
	defer srv.Close()
	provider := OpenCodeGoProfile()
	provider.TokenURL = srv.URL + "/token"
	exchanger := NewExchanger(srv.Client())
	_, err := exchanger.Refresh(context.Background(), provider, domainoauth.TokenSet{RefreshToken: "rt-revoked"})
	if err == nil {
		t.Fatal("invalid_grant refresh accepted")
	}
	if !errors.Is(err, domainoauth.ErrReconnectRequired) {
		t.Fatalf("err = %v, want ErrReconnectRequired", err)
	}
}

type stubOAuthService struct{ beginCalls int }

func (s *stubOAuthService) Begin(context.Context, domainoauth.Provider, string) (domainoauth.Authorization, error) {
	s.beginCalls++
	return domainoauth.Authorization{URL: "https://example.com/auth"}, nil
}

func (s *stubOAuthService) Complete(context.Context, domainoauth.Provider, string, string, string) (domainoauth.TokenSet, error) {
	return domainoauth.TokenSet{}, nil
}

func TestOAuthCallbackHandlerDoesNotExposeDeviceProfiles(t *testing.T) {
	service := &stubOAuthService{}
	handler, err := NewWithLogger(service, map[string]domainoauth.Provider{
		"opencode-go": OpenCodeGoProfile(),
	}, "https://gateway.example.com", nil)
	if err != nil {
		t.Fatalf("NewWithLogger: %v", err)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/admin/oauth/opencode-go/start", nil)
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("device profile start status = %d, want 404", recorder.Code)
	}
	if service.beginCalls != 0 {
		t.Fatalf("device profile reached authorization-code service: calls=%d", service.beginCalls)
	}
}
