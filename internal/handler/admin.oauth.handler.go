package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
)

const (
	defaultTokenRequestTimeout = 15 * time.Second
	maxOAuthErrorBodyBytes     = 16 << 10
	maxOAuthTokenBodyBytes     = 1 << 20
)

type Exchanger struct {
	client      *http.Client
	now         func() time.Time
	antigravity antigravityOAuthEndpoints
}

func NewExchanger(client *http.Client) *Exchanger {
	if client == nil {
		client = &http.Client{Timeout: defaultTokenRequestTimeout}
	}
	return &Exchanger{client: client, now: time.Now}
}

func (e *Exchanger) Exchange(ctx context.Context, provider domainoauth.Provider, request dto.ExchangeRequest) (domainoauth.TokenSet, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {provider.ClientID},
		"code":          {request.Code},
		"code_verifier": {request.CodeVerifier},
		"redirect_uri":  {request.RedirectURI},
	}
	if provider.ClientSecret != "" {
		form.Set("client_secret", provider.ClientSecret)
	}
	tokens, err := e.exchangeForm(ctx, provider.TokenURL, form)
	if err != nil {
		return domainoauth.TokenSet{}, err
	}
	if provider.PostExchangeKind == "antigravity" {
		tokens = e.enrichAntigravity(ctx, tokens)
	}
	return tokens, nil
}

func (e *Exchanger) Refresh(ctx context.Context, provider domainoauth.Provider, current domainoauth.TokenSet) (domainoauth.TokenSet, error) {
	if strings.TrimSpace(current.RefreshToken) == "" {
		return domainoauth.TokenSet{}, fmt.Errorf("OAuth refresh token must not be empty")
	}
	var (
		tokens domainoauth.TokenSet
		err    error
	)
	if provider.EffectiveFlow() == domainoauth.FlowDeviceCode {
		tokens, err = e.refreshDevice(ctx, provider, current.RefreshToken)
	} else {
		form := url.Values{
			"grant_type":    {"refresh_token"},
			"client_id":     {provider.ClientID},
			"refresh_token": {current.RefreshToken},
		}
		if provider.ClientSecret != "" {
			form.Set("client_secret", provider.ClientSecret)
		}
		tokens, err = e.exchangeForm(ctx, provider.TokenURL, form)
	}
	if err != nil {
		return domainoauth.TokenSet{}, err
	}
	if tokens.Email == "" {
		tokens.Email = current.Email
	}
	if tokens.ProjectID == "" {
		tokens.ProjectID = current.ProjectID
	}
	if tokens.RefreshToken == "" {
		tokens.RefreshToken = current.RefreshToken
	}
	return tokens, nil
}

// refreshDevice posts the JSON refresh_token grant used by OpenCode Console.
// The console rotates both tokens, so a returned refresh_token must be kept.
func (e *Exchanger) refreshDevice(ctx context.Context, provider domainoauth.Provider, refreshToken string) (domainoauth.TokenSet, error) {
	payload, err := json.Marshal(struct {
		GrantType    string `json:"grant_type"`
		RefreshToken string `json:"refresh_token"`
		ClientID     string `json:"client_id"`
	}{
		GrantType:    "refresh_token",
		RefreshToken: refreshToken,
		ClientID:     provider.ClientID,
	})
	if err != nil {
		return domainoauth.TokenSet{}, fmt.Errorf("encode OAuth refresh request: %w", err)
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.TokenURL, bytes.NewReader(payload))
	if err != nil {
		return domainoauth.TokenSet{}, fmt.Errorf("build OAuth refresh request: %w", err)
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "application/json")
	if provider.UserAgent != "" {
		httpRequest.Header.Set("User-Agent", provider.UserAgent)
	}
	response, err := e.client.Do(httpRequest)
	if err != nil {
		return domainoauth.TokenSet{}, fmt.Errorf("OAuth refresh request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		code, _ := tokenEndpointErrorCode(response.Body)
		if response.StatusCode == http.StatusBadRequest && code == "invalid_grant" {
			return domainoauth.TokenSet{}, fmt.Errorf("%w: OAuth token endpoint rejected the refresh grant (%s)", domainoauth.ErrReconnectRequired, code)
		}
		return domainoauth.TokenSet{}, tokenEndpointErrorFromCode(response.StatusCode, code)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxOAuthTokenBodyBytes+1))
	if err != nil {
		return domainoauth.TokenSet{}, fmt.Errorf("read OAuth refresh response: %w", err)
	}
	if len(body) > maxOAuthTokenBodyBytes {
		return domainoauth.TokenSet{}, fmt.Errorf("OAuth refresh response exceeds %d byte limit", maxOAuthTokenBodyBytes)
	}
	return e.decodeTokenResponse(body)
}

func (e *Exchanger) exchangeForm(ctx context.Context, tokenURL string, form url.Values) (domainoauth.TokenSet, error) {
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return domainoauth.TokenSet{}, fmt.Errorf("build OAuth token request: %w", err)
	}
	httpRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	httpRequest.Header.Set("Accept", "application/json")

	response, err := e.client.Do(httpRequest)
	if err != nil {
		return domainoauth.TokenSet{}, fmt.Errorf("OAuth token request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return domainoauth.TokenSet{}, tokenEndpointError(response.StatusCode, response.Body)
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, maxOAuthTokenBodyBytes+1))
	if err != nil {
		return domainoauth.TokenSet{}, fmt.Errorf("read OAuth token response: %w", err)
	}
	if len(body) > maxOAuthTokenBodyBytes {
		return domainoauth.TokenSet{}, fmt.Errorf("OAuth token response exceeds %d byte limit", maxOAuthTokenBodyBytes)
	}

	return e.decodeTokenResponse(body)
}

func (e *Exchanger) decodeTokenResponse(body []byte) (domainoauth.TokenSet, error) {
	var payload struct {
		AccessToken  string          `json:"access_token"`
		RefreshToken string          `json:"refresh_token"`
		TokenType    string          `json:"token_type"`
		Scope        string          `json:"scope"`
		ExpiresIn    json.RawMessage `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return domainoauth.TokenSet{}, fmt.Errorf("decode OAuth token response: %w", err)
	}

	tokens := domainoauth.TokenSet{
		AccessToken:  strings.TrimSpace(payload.AccessToken),
		RefreshToken: strings.TrimSpace(payload.RefreshToken),
		TokenType:    strings.TrimSpace(payload.TokenType),
		Scope:        strings.TrimSpace(payload.Scope),
	}
	if seconds, ok := parseExpiresIn(payload.ExpiresIn); ok && seconds > 0 {
		tokens.ExpiresAt = e.now().UTC().Add(time.Duration(seconds) * time.Second)
	}
	return tokens, nil
}

func tokenEndpointError(status int, body io.Reader) error {
	code, _ := tokenEndpointErrorCode(body)
	return tokenEndpointErrorFromCode(status, code)
}

func tokenEndpointErrorCode(body io.Reader) (string, error) {
	var payload struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(body, maxOAuthErrorBodyBytes)).Decode(&payload)
	return safeOAuthErrorCode(payload.Error), nil
}

func tokenEndpointErrorFromCode(status int, code string) error {
	if code != "" {
		return fmt.Errorf("OAuth token endpoint returned %d (%s)", status, code)
	}
	return fmt.Errorf("OAuth token endpoint returned %d", status)
}

func safeOAuthErrorCode(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 64 {
		return ""
	}
	for _, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' {
			continue
		}
		return ""
	}
	return value
}

func parseExpiresIn(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	var integer int64
	if err := json.Unmarshal(raw, &integer); err == nil {
		return integer, true
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return 0, false
	}
	integer, err := strconv.ParseInt(text, 10, 64)
	return integer, err == nil
}

type OAuthService interface {
	Begin(context.Context, domainoauth.Provider, string) (domainoauth.Authorization, error)
	Complete(context.Context, domainoauth.Provider, string, string, string) (domainoauth.TokenSet, error)
}

type oauthCallbackHandler struct {
	service       OAuthService
	providers     map[string]domainoauth.Provider
	publicBaseURL string
	logger        *slog.Logger
}

func NewWithLogger(service OAuthService, providers map[string]domainoauth.Provider, publicBaseURL string, logger *slog.Logger) (http.Handler, error) {
	if service == nil {
		return nil, fmt.Errorf("OAuth service is not configured")
	}
	if logger == nil {
		logger = slog.Default()
	}
	base, err := url.Parse(strings.TrimRight(publicBaseURL, "/"))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("OAuth public base URL must be absolute")
	}
	if base.Scheme != "https" && !(base.Scheme == "http" && loopback(base.Hostname())) {
		return nil, fmt.Errorf("OAuth public base URL must use HTTPS except for loopback hosts")
	}
	copyProviders := make(map[string]domainoauth.Provider, len(providers))
	for id, provider := range providers {
		if provider.EffectiveFlow() != domainoauth.FlowAuthorizationCode {
			continue
		}
		copyProviders[id] = provider
	}
	return &oauthCallbackHandler{service: service, providers: copyProviders, publicBaseURL: strings.TrimRight(base.String(), "/"), logger: logger}, nil
}

func (h *oauthCallbackHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// OAuth start/callback responses carry one-time authorization state and must
	// never be stored by a shared cache.
	w.Header().Set("Cache-Control", "no-store")
	providerID := r.PathValue("provider")
	provider, ok := h.providers[providerID]
	if !ok {
		writeError(w, http.StatusNotFound, "unknown OAuth provider")
		return
	}
	if strings.HasSuffix(r.URL.Path, "/start") {
		h.start(w, r, providerID, provider)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/callback") {
		h.callback(w, r, providerID, provider)
		return
	}
	writeError(w, http.StatusNotFound, "OAuth endpoint not found")
}

func (h *oauthCallbackHandler) start(w http.ResponseWriter, r *http.Request, providerID string, provider domainoauth.Provider) {
	authorization, err := h.service.Begin(r.Context(), provider, h.callbackURL(providerID))
	if err != nil {
		h.logFailure(r, providerID, "start", err)
		writeError(w, http.StatusBadRequest, "OAuth authorization could not be started")
		return
	}
	http.Redirect(w, r, authorization.URL, http.StatusSeeOther)
}

func (h *oauthCallbackHandler) callback(w http.ResponseWriter, r *http.Request, providerID string, provider domainoauth.Provider) {
	if r.URL.Query().Get("error") != "" {
		writeError(w, http.StatusBadRequest, "OAuth provider rejected the authorization request")
		return
	}
	tokens, err := h.service.Complete(r.Context(), provider, r.URL.Query().Get("state"), r.URL.Query().Get("code"), h.callbackURL(providerID))
	if err != nil {
		h.logFailure(r, providerID, "callback", err)
		writeError(w, http.StatusBadRequest, "OAuth authorization could not be completed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	res := map[string]string{"status": "connected", "provider": providerID}
	if tokens.Email != "" {
		res["email"] = tokens.Email
	}
	if tokens.ProjectID != "" {
		res["project_id"] = tokens.ProjectID
	}
	_ = json.NewEncoder(w).Encode(res)
}

func (h *oauthCallbackHandler) logFailure(r *http.Request, providerID, operation string, err error) {
	h.logger.Warn("OAuth request failed",
		"provider", providerID,
		"operation", operation,
		"request_id", r.Header.Get("X-Request-ID"),
		"error", err,
	)
}

func (h *oauthCallbackHandler) callbackURL(providerID string) string {
	return h.publicBaseURL + "/oauth/" + url.PathEscape(providerID) + "/callback"
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": message}})
}

// writeMethodNotAllowed answers 405 with the Allow header RFC 9110 §15.5.10
// requires, matching what the standard mux already emits elsewhere on this
// listener.
func writeMethodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

func loopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

const (
	GoogleAuthorizationURL = "https://accounts.google.com/o/oauth2/v2/auth"
	GoogleTokenURL         = "https://oauth2.googleapis.com/token"
)

func GenericProfile(options dto.ProfileOptions) (domainoauth.Provider, error) {
	provider := domainoauth.Provider{
		ID:                  strings.TrimSpace(options.ProviderID),
		ClientID:            strings.TrimSpace(options.ClientID),
		ClientSecret:        strings.TrimSpace(options.ClientSecret),
		AuthorizationURL:    strings.TrimSpace(options.AuthorizationURL),
		TokenURL:            strings.TrimSpace(options.TokenURL),
		Scopes:              append([]string(nil), options.Scopes...),
		AuthorizationParams: cloneMap(options.AuthorizationParams),
	}
	if err := provider.Validate(); err != nil {
		return domainoauth.Provider{}, fmt.Errorf("OAuth provider profile: %w", err)
	}
	return provider, nil
}

func GeminiProfile(options dto.ProfileOptions) (domainoauth.Provider, error) {
	defaults := dto.ProfileOptions{
		ProviderID:       "gemini",
		ClientID:         options.ClientID,
		AuthorizationURL: GoogleAuthorizationURL,
		TokenURL:         GoogleTokenURL,
		Scopes: []string{
			"https://www.googleapis.com/auth/cloud-platform",
			"https://www.googleapis.com/auth/generative-language.retriever",
		},
		AuthorizationParams: map[string]string{
			"access_type":            "offline",
			"include_granted_scopes": "true",
			"prompt":                 "consent",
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
	return GenericProfile(defaults)
}

func cloneMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	result := make(map[string]string, len(values))
	for key, value := range values {
		result[key] = value
	}
	return result
}
