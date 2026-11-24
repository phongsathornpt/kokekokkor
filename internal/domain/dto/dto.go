// Package dto owns application-facing data contracts for the flat
// clean-architecture boundary. Wire codecs stay in protocol adapters;
// usecases may marshal/unmarshal these DTOs but must not declare new
// DTO structs or JSON tags elsewhere.
package dto

import (
	"github.com/phongsathornpt/kokekokkor/internal/domain/credential"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

// ExchangeRequest is the application DTO for OAuth authorization-code
// exchange. Provider wire token payloads stay in provider/oauth.
type ExchangeRequest struct {
	Code         string
	CodeVerifier string
	RedirectURI  string
}

// OAuthProvider is the serializable application view of an OAuth provider.
type OAuthProvider struct {
	ID                  string            `json:"id"`
	AuthorizationURL    string            `json:"authorization_url"`
	TokenURL            string            `json:"token_url"`
	ClientID            string            `json:"client_id"`
	Scopes              []string          `json:"scopes,omitempty"`
	AuthorizationParams map[string]string `json:"authorization_params,omitempty"`
}

// TokenSet is the serializable application view of OAuth tokens.
type TokenSet struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	TokenType    string `json:"token_type,omitempty"`
	Scope        string `json:"scope,omitempty"`
	ExpiresAt    int64  `json:"expires_at"`
}

// UpstreamRequest is the application DTO for translated upstream calls.
// Native passthrough still uses the reverse-proxy fast path.
type UpstreamRequest struct {
	Method   string              `json:"method"`
	Path     string              `json:"path"`
	RawQuery string              `json:"raw_query,omitempty"`
	Header   map[string][]string `json:"header,omitempty"`
	Body     []byte              `json:"body,omitempty"`
}

// UpstreamResponse is the application DTO for translated upstream results.
type UpstreamResponse struct {
	StatusCode int                 `json:"status_code"`
	Header     map[string][]string `json:"header,omitempty"`
	Body       []byte              `json:"body,omitempty"`
}

// CredentialRef identifies one sealed credential envelope.
type CredentialRef struct {
	ProviderID string `json:"provider_id"`
	Kind       string `json:"kind"`
}

// CredentialKinds exposes the allowed credential kinds without importing
// the credential package from usecase/handler code.
const (
	CredentialKindAPIKey = string(credential.KindAPIKey)
)

// ToDomain converts DTO contracts to domain values without JSON tags in
// usecase/repository layers.
func ToDomainProvider(in OAuthProvider) domainoauth.Provider {
	return domainoauth.Provider{
		ID:                  in.ID,
		AuthorizationURL:    in.AuthorizationURL,
		TokenURL:            in.TokenURL,
		ClientID:            in.ClientID,
		Scopes:              append([]string(nil), in.Scopes...),
		AuthorizationParams: in.AuthorizationParams,
	}
}

func ToDomainExchange(in ExchangeRequest) (string, string, string) {
	return in.Code, in.CodeVerifier, in.RedirectURI
}

// ProviderProtocols exposes canonical protocol names for DTO callers.
func ProviderProtocols() []string {
	return []string{string(provider.ProtocolOpenAI), string(provider.ProtocolAnthropic), string(provider.ProtocolGemini)}
}

// LLM aliases keep handler/usecase signatures on DTO without importing llm.
type LLMMessage = llm.Message
type LLMRequest = llm.Request
type LLMResponse = llm.Response
