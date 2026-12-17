package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
)

func TestAntigravityProfileDefaults(t *testing.T) {
	profile, err := AntigravityProfile(dto.ProfileOptions{
		ClientID:     "ag-client-id",
		ClientSecret: "ag-client-secret",
	})
	if err != nil {
		t.Fatalf("AntigravityProfile: %v", err)
	}
	if profile.ID != "antigravity" {
		t.Fatalf("ID = %q, want antigravity", profile.ID)
	}
	if profile.ClientSecret != "ag-client-secret" {
		t.Fatalf("ClientSecret = %q, want ag-client-secret", profile.ClientSecret)
	}
	if profile.PostExchangeKind != "antigravity" {
		t.Fatalf("PostExchangeKind = %q, want antigravity", profile.PostExchangeKind)
	}
	if profile.AuthorizationParams["access_type"] != "offline" || profile.AuthorizationParams["prompt"] != "consent" {
		t.Fatalf("unexpected AuthorizationParams: %+v", profile.AuthorizationParams)
	}
	if len(profile.Scopes) != 5 {
		t.Fatalf("Scopes len = %d, want 5", len(profile.Scopes))
	}
}

func TestAntigravityExchangePostExchangeAndRefresh(t *testing.T) {
	var seenClientSecret string
	var seenOnboardTier string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			seenClientSecret = r.Form.Get("client_secret")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"at-1","refresh_token":"rt-1","token_type":"Bearer","expires_in":3600}`))
		case "/userinfo":
			if r.Header.Get("Authorization") != "Bearer at-1" {
				t.Fatalf("missing bearer on userinfo: %q", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"email":"ag@example.com"}`))
		case "/loadCodeAssist":
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":{"id":"proj-123"},"allowedTiers":[{"id":"free-tier","isDefault":false},{"id":"pro-tier","isDefault":true}]}`))
		case "/onboardUser":
			raw, _ := io.ReadAll(r.Body)
			var body struct {
				TierID string `json:"tierId"`
			}
			_ = json.Unmarshal(raw, &body)
			seenOnboardTier = body.TierID
			_, _ = w.Write([]byte(`{"done":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ex := NewExchanger(srv.Client())
	ex.antigravity = antigravityOAuthEndpoints{
		userInfoURL:       srv.URL + "/userinfo",
		loadCodeAssistURL: srv.URL + "/loadCodeAssist",
		onboardUserURL:    srv.URL + "/onboardUser",
	}

	provider := domainoauth.Provider{
		ID:               "antigravity",
		AuthorizationURL: "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL:         srv.URL + "/token",
		ClientID:         "cid",
		ClientSecret:     "csec",
		PostExchangeKind: "antigravity",
	}

	tokens, err := ex.Exchange(context.Background(), provider, dto.ExchangeRequest{
		Code:         "code-1",
		CodeVerifier: "ver-1",
		RedirectURI:  "http://127.0.0.1:8080/oauth/antigravity/callback",
	})
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if seenClientSecret != "csec" {
		t.Fatalf("seenClientSecret = %q, want csec", seenClientSecret)
	}
	if tokens.Email != "ag@example.com" || tokens.ProjectID != "proj-123" {
		t.Fatalf("tokens = %+v, want Email=ag@example.com ProjectID=proj-123", tokens)
	}
	if seenOnboardTier != "pro-tier" {
		t.Fatalf("seenOnboardTier = %q, want pro-tier", seenOnboardTier)
	}

	// Refresh preserves Email & ProjectID and includes client_secret.
	seenClientSecret = ""
	refreshed, err := ex.Refresh(context.Background(), provider, tokens)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if seenClientSecret != "csec" {
		t.Fatalf("refresh client_secret = %q, want csec", seenClientSecret)
	}
	if refreshed.Email != "ag@example.com" || refreshed.ProjectID != "proj-123" {
		t.Fatalf("refreshed lost metadata: %+v", refreshed)
	}
}

func TestParseProjectID(t *testing.T) {
	if got := parseProjectID(json.RawMessage(`"str-proj"`)); got != "str-proj" {
		t.Fatalf("string project = %q", got)
	}
	if got := parseProjectID(json.RawMessage(`{"id":"obj-proj"}`)); got != "obj-proj" {
		t.Fatalf("object project = %q", got)
	}
	if got := parseProjectID(json.RawMessage(`null`)); !strings.EqualFold(got, "") {
		t.Fatalf("null project = %q", got)
	}
}
