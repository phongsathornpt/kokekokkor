package handler

// oauth.antigravity.handler.go — Antigravity OAuth2 profile preset and
// post-exchange CloudCode userinfo/loadCodeAssist/onboardUser enrichment.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
)

const (
	AntigravityUserInfoURL       = "https://www.googleapis.com/oauth2/v1/userinfo"
	AntigravityLoadCodeAssistURL = "https://cloudcode-pa.googleapis.com/v1internal:loadCodeAssist"
	AntigravityOnboardUserURL    = "https://cloudcode-pa.googleapis.com/v1internal:onboardUser"
	antigravityPostExchangeLimit = 64 << 10
	antigravityDefaultTierID     = "legacy-tier"
	antigravityDefaultProviderID = "antigravity"
)

type antigravityOAuthEndpoints struct {
	userInfoURL       string
	loadCodeAssistURL string
	onboardUserURL    string
}

func defaultAntigravityEndpoints() antigravityOAuthEndpoints {
	return antigravityOAuthEndpoints{
		userInfoURL:       AntigravityUserInfoURL,
		loadCodeAssistURL: AntigravityLoadCodeAssistURL,
		onboardUserURL:    AntigravityOnboardUserURL,
	}
}

// AntigravityProfile builds the Google OAuth2 provider profile for Antigravity
// CloudCode authentication, matching 9router's scopes and post-exchange flow.
func AntigravityProfile(options dto.ProfileOptions) (domainoauth.Provider, error) {
	defaults := dto.ProfileOptions{
		ProviderID:       antigravityDefaultProviderID,
		ClientID:         options.ClientID,
		ClientSecret:     options.ClientSecret,
		AuthorizationURL: GoogleAuthorizationURL,
		TokenURL:         GoogleTokenURL,
		Scopes: []string{
			"https://www.googleapis.com/auth/cloud-platform",
			"https://www.googleapis.com/auth/userinfo.email",
			"https://www.googleapis.com/auth/userinfo.profile",
			"https://www.googleapis.com/auth/cclog",
			"https://www.googleapis.com/auth/experimentsandconfigs",
		},
		AuthorizationParams: map[string]string{
			"access_type": "offline",
			"prompt":      "consent",
		},
	}
	if value := strings.TrimSpace(options.ProviderID); value != "" {
		defaults.ProviderID = value
	}
	if value := strings.TrimSpace(options.AuthorizationURL); value != "" {
		defaults.AuthorizationURL = value
	}
	if value := strings.TrimSpace(options.TokenURL); value != "" {
		defaults.TokenURL = value
	}
	if len(options.Scopes) != 0 {
		defaults.Scopes = append([]string(nil), options.Scopes...)
	}
	for key, value := range options.AuthorizationParams {
		defaults.AuthorizationParams[key] = value
	}
	profile, err := GenericProfile(defaults)
	if err != nil {
		return domainoauth.Provider{}, err
	}
	profile.PostExchangeKind = "antigravity"
	return profile, nil
}

func antigravityPlatformEnum() int {
	switch runtime.GOOS {
	case "darwin":
		if runtime.GOARCH == "arm64" {
			return 2
		}
		return 1
	case "linux":
		if runtime.GOARCH == "arm64" {
			return 4
		}
		return 3
	case "windows":
		return 5
	default:
		return 0
	}
}

func antigravityLoadUserAgent() string {
	return fmt.Sprintf("antigravity/%s %s/%s", domainmitm.AntigravityIDEVersion, runtime.GOOS, runtime.GOARCH)
}

func (e *Exchanger) enrichAntigravity(ctx context.Context, tokens domainoauth.TokenSet) domainoauth.TokenSet {
	if strings.TrimSpace(tokens.AccessToken) == "" {
		return tokens
	}
	ep := e.antigravity
	if ep.userInfoURL == "" {
		ep = defaultAntigravityEndpoints()
	}

	if email := fetchAntigravityUserEmail(ctx, e.client, ep.userInfoURL, tokens.AccessToken); email != "" {
		tokens.Email = email
	}

	metadata := map[string]int{
		"ideType":    9,
		"platform":   antigravityPlatformEnum(),
		"pluginType": 2,
	}
	projectID, tierID := loadAntigravityCodeAssist(ctx, e.client, ep.loadCodeAssistURL, tokens.AccessToken, metadata)
	if projectID != "" {
		tokens.ProjectID = projectID
		onboardAntigravityUser(ctx, e.client, ep.onboardUserURL, tokens.AccessToken, tierID, metadata)
	}
	return tokens
}

func fetchAntigravityUserEmail(ctx context.Context, client *http.Client, userInfoURL, accessToken string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userInfoURL+"?alt=json", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("X-Request-Source", "local")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	var payload struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, antigravityPostExchangeLimit)).Decode(&payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.Email)
}

func loadAntigravityCodeAssist(ctx context.Context, client *http.Client, endpoint, accessToken string, metadata map[string]int) (projectID, tierID string) {
	tierID = antigravityDefaultTierID
	body, err := json.Marshal(map[string]any{"metadata": metadata})
	if err != nil {
		return "", tierID
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", tierID
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", antigravityLoadUserAgent())
	req.Header.Set("X-Request-Source", "local")

	resp, err := client.Do(req)
	if err != nil {
		return "", tierID
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", tierID
	}
	var payload struct {
		CloudAICompanionProject json.RawMessage `json:"cloudaicompanionProject"`
		AllowedTiers            []struct {
			ID        string `json:"id"`
			IsDefault bool   `json:"isDefault"`
		} `json:"allowedTiers"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, antigravityPostExchangeLimit)).Decode(&payload); err != nil {
		return "", tierID
	}
	projectID = parseProjectID(payload.CloudAICompanionProject)
	for _, t := range payload.AllowedTiers {
		if t.IsDefault && strings.TrimSpace(t.ID) != "" {
			tierID = strings.TrimSpace(t.ID)
			break
		}
	}
	return projectID, tierID
}

func parseProjectID(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return ""
	}
	var asString string
	if err := json.Unmarshal(trimmed, &asString); err == nil {
		return strings.TrimSpace(asString)
	}
	var asObj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(trimmed, &asObj); err == nil {
		return strings.TrimSpace(asObj.ID)
	}
	return ""
}

func onboardAntigravityUser(ctx context.Context, client *http.Client, endpoint, accessToken, tierID string, metadata map[string]int) {
	body, err := json.Marshal(map[string]any{
		"tierId":   tierID,
		"metadata": metadata,
	})
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", antigravityLoadUserAgent())
	req.Header.Set("X-Request-Source", "local")

	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_ = resp.Body.Close()
}
