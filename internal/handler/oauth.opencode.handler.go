package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
)

const (
	OpenCodeGoClientID      = "opencode-cli"
	OpenCodeGoUserAgent     = "opencode/1.18.31"
	OpenCodeGoDeviceCodeURL = "https://opencode.ai/console/auth/device/code"
	OpenCodeGoTokenURL      = "https://opencode.ai/console/auth/device/token"
	deviceGrantType         = "urn:ietf:params:oauth:grant-type:device_code"

	opencodeDeviceRequestTimeout = 20 * time.Second
	maxDeviceResponseBytes       = 1 << 20
	maxDeviceErrorBytes          = 16 << 10
	opencodeDeviceEnrichTimeout  = 10 * time.Second
)

// OpenCodeGoProfile returns the built-in OpenCode Console device-login profile
// shared by OpenCode Go. The client ID is the public CLI client ID.
func OpenCodeGoProfile() domainoauth.Provider {
	return domainoauth.Provider{
		ID:             "opencode-go",
		ClientID:       OpenCodeGoClientID,
		DeviceCodeURL:  OpenCodeGoDeviceCodeURL,
		TokenURL:       OpenCodeGoTokenURL,
		Flow:           domainoauth.FlowDeviceCode,
		DeviceScopeOrg: true,
		RefreshLead:    5 * time.Minute,
		UserAgent:      OpenCodeGoUserAgent,
	}
}

// OpenCodeDeviceClient is the wire client for OpenCode Console's RFC 8628
// device flow. It never logs device codes or tokens.
type OpenCodeDeviceClient struct {
	client *http.Client
	now    func() time.Time
}

func NewOpenCodeDeviceClient(client *http.Client) *OpenCodeDeviceClient {
	if client == nil {
		client = &http.Client{Timeout: opencodeDeviceRequestTimeout}
	}
	return &OpenCodeDeviceClient{client: client, now: time.Now}
}

func (c *OpenCodeDeviceClient) RequestDeviceCode(ctx context.Context, provider domainoauth.Provider) (domainoauth.DeviceCode, error) {
	payload, err := json.Marshal(struct {
		ClientID         string `json:"client_id"`
		SupportsOrgScope bool   `json:"supports_org_scope"`
	}{
		ClientID:         provider.ClientID,
		SupportsOrgScope: provider.DeviceScopeOrg,
	})
	if err != nil {
		return domainoauth.DeviceCode{}, fmt.Errorf("encode OpenCode device code request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.DeviceCodeURL, bytes.NewReader(payload))
	if err != nil {
		return domainoauth.DeviceCode{}, fmt.Errorf("build OpenCode device code request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	if provider.UserAgent != "" {
		request.Header.Set("User-Agent", provider.UserAgent)
	}
	response, err := c.client.Do(request)
	if err != nil {
		return domainoauth.DeviceCode{}, fmt.Errorf("OpenCode device code request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return domainoauth.DeviceCode{}, tokenEndpointError(response.StatusCode, response.Body)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDeviceResponseBytes+1))
	if err != nil {
		return domainoauth.DeviceCode{}, fmt.Errorf("read OpenCode device code response: %w", err)
	}
	if len(body) > maxDeviceResponseBytes {
		return domainoauth.DeviceCode{}, fmt.Errorf("OpenCode device code response exceeds %d byte limit", maxDeviceResponseBytes)
	}
	var decoded struct {
		DeviceCode              string          `json:"device_code"`
		UserCode                string          `json:"user_code"`
		VerificationURI         string          `json:"verification_uri"`
		VerificationURIComplete string          `json:"verification_uri_complete"`
		ExpiresIn               json.RawMessage `json:"expires_in"`
		Interval                json.RawMessage `json:"interval"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return domainoauth.DeviceCode{}, fmt.Errorf("decode OpenCode device code response: %w", err)
	}
	base, err := url.Parse(provider.DeviceCodeURL)
	if err != nil {
		return domainoauth.DeviceCode{}, fmt.Errorf("parse OpenCode device code URL: %w", err)
	}
	verificationURI, err := resolveOpenCodeURL(decoded.VerificationURI, base)
	if err != nil {
		return domainoauth.DeviceCode{}, fmt.Errorf("invalid OpenCode verification URI: %w", err)
	}
	verificationCompleteRaw := decoded.VerificationURIComplete
	if strings.TrimSpace(verificationCompleteRaw) == "" {
		verificationCompleteRaw = decoded.VerificationURI
	}
	verificationComplete, err := resolveOpenCodeURL(verificationCompleteRaw, base)
	if err != nil {
		return domainoauth.DeviceCode{}, fmt.Errorf("invalid OpenCode verification URI: %w", err)
	}
	expiresIn := 600 * time.Second
	if seconds, ok := parseExpiresIn(decoded.ExpiresIn); ok && seconds > 0 {
		expiresIn = time.Duration(seconds) * time.Second
	}
	interval := 5 * time.Second
	if seconds, ok := parseExpiresIn(decoded.Interval); ok && seconds > 0 {
		interval = time.Duration(seconds) * time.Second
	}
	return domainoauth.DeviceCode{
		DeviceCode:              strings.TrimSpace(decoded.DeviceCode),
		UserCode:                strings.TrimSpace(decoded.UserCode),
		VerificationURI:         verificationURI,
		VerificationURIComplete: verificationComplete,
		ExpiresIn:               expiresIn,
		Interval:                interval,
	}, nil
}

func (c *OpenCodeDeviceClient) PollDeviceToken(ctx context.Context, provider domainoauth.Provider, deviceCode string) (domainoauth.DeviceTokenResult, error) {
	payload, err := json.Marshal(struct {
		GrantType  string `json:"grant_type"`
		DeviceCode string `json:"device_code"`
		ClientID   string `json:"client_id"`
	}{
		GrantType:  deviceGrantType,
		DeviceCode: deviceCode,
		ClientID:   provider.ClientID,
	})
	if err != nil {
		return domainoauth.DeviceTokenResult{}, fmt.Errorf("encode OpenCode device token request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.TokenURL, bytes.NewReader(payload))
	if err != nil {
		return domainoauth.DeviceTokenResult{}, fmt.Errorf("build OpenCode device token request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	if provider.UserAgent != "" {
		request.Header.Set("User-Agent", provider.UserAgent)
	}
	response, err := c.client.Do(request)
	if err != nil {
		return domainoauth.DeviceTokenResult{Status: domainoauth.DeviceTokenTransient}, nil
	}
	defer response.Body.Close()

	if response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= http.StatusInternalServerError {
		return domainoauth.DeviceTokenResult{Status: domainoauth.DeviceTokenTransient}, nil
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDeviceResponseBytes+1))
	if err != nil || len(body) > maxDeviceResponseBytes {
		return domainoauth.DeviceTokenResult{Status: domainoauth.DeviceTokenTransient}, nil
	}
	var decoded struct {
		AccessToken  string          `json:"access_token"`
		RefreshToken string          `json:"refresh_token"`
		TokenType    string          `json:"token_type"`
		Scope        string          `json:"scope"`
		ExpiresIn    json.RawMessage `json:"expires_in"`
		Error        string          `json:"error"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			return domainoauth.DeviceTokenResult{Status: domainoauth.DeviceTokenError, ErrorCode: "invalid_response"}, nil
		}
		return domainoauth.DeviceTokenResult{Status: domainoauth.DeviceTokenError, ErrorCode: "token_endpoint_error"}, nil
	}
	if code := strings.TrimSpace(decoded.Error); code != "" {
		switch code {
		case "authorization_pending":
			return domainoauth.DeviceTokenResult{Status: domainoauth.DeviceTokenPending}, nil
		case "slow_down":
			return domainoauth.DeviceTokenResult{Status: domainoauth.DeviceTokenSlowDown}, nil
		default:
			code = safeOAuthErrorCode(code)
			if code == "" {
				code = "device_login_failed"
			}
			return domainoauth.DeviceTokenResult{Status: domainoauth.DeviceTokenError, ErrorCode: code}, nil
		}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return domainoauth.DeviceTokenResult{Status: domainoauth.DeviceTokenError, ErrorCode: "token_endpoint_error"}, nil
	}
	if strings.TrimSpace(decoded.AccessToken) == "" {
		return domainoauth.DeviceTokenResult{Status: domainoauth.DeviceTokenError, ErrorCode: "no_access_token"}, nil
	}
	tokens := domainoauth.TokenSet{
		AccessToken:  strings.TrimSpace(decoded.AccessToken),
		RefreshToken: strings.TrimSpace(decoded.RefreshToken),
		TokenType:    strings.TrimSpace(decoded.TokenType),
		Scope:        strings.TrimSpace(decoded.Scope),
	}
	if seconds, ok := parseExpiresIn(decoded.ExpiresIn); ok && seconds > 0 {
		tokens.ExpiresAt = c.now().UTC().Add(time.Duration(seconds) * time.Second)
	}
	tokens.Email = c.fetchConsoleEmail(ctx, provider, tokens.AccessToken)
	return domainoauth.DeviceTokenResult{Status: domainoauth.DeviceTokenSuccess, TokenSet: tokens}, nil
}

// fetchConsoleEmail is best-effort metadata enrichment; failure never discards
// an otherwise valid token grant.
func (c *OpenCodeDeviceClient) fetchConsoleEmail(ctx context.Context, provider domainoauth.Provider, accessToken string) string {
	base, err := url.Parse(provider.TokenURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return ""
	}
	userURL := base.Scheme + "://" + base.Host + "/console/api/user"
	enrichCtx, cancel := context.WithTimeout(ctx, opencodeDeviceEnrichTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(enrichCtx, http.MethodGet, userURL, nil)
	if err != nil {
		return ""
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	request.Header.Set("Accept", "application/json")
	if provider.UserAgent != "" {
		request.Header.Set("User-Agent", provider.UserAgent)
	}
	response, err := c.client.Do(request)
	if err != nil {
		return ""
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDeviceErrorBytes))
	if err != nil {
		return ""
	}
	var user struct {
		Email string `json:"email"`
	}
	if json.Unmarshal(body, &user) != nil {
		return ""
	}
	return strings.TrimSpace(user.Email)
}

func resolveOpenCodeURL(raw string, base *url.URL) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("URL must not be empty")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if !parsed.IsAbs() && base != nil {
		parsed = base.ResolveReference(parsed)
	}
	if parsed.Scheme != "https" || parsed.Host == "" {
		return "", fmt.Errorf("URL must be absolute HTTPS")
	}
	return parsed.String(), nil
}
