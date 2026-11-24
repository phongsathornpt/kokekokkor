// Package dto owns application-facing data contracts for the flat
// clean-architecture boundary. Wire codecs stay in protocol adapters;
// usecases may marshal/unmarshal these DTOs but must not declare new
// DTO structs or JSON tags elsewhere.
package dto

import (
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

// ExchangeRequest is the application DTO for OAuth authorization-code
// exchange. Provider wire token payloads stay in provider/oauth.
type ExchangeRequest struct {
	Code         string
	CodeVerifier string
	RedirectURI  string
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

// RouteLookup is the transport-neutral routing key: client protocol +
// operation + model. Handlers map HTTP (method/path/body model) into this
// DTO before calling the gateway usecase.
type RouteLookup struct {
	Protocol  string `json:"protocol"`
	Operation string `json:"operation,omitempty"`
	Model     string `json:"model,omitempty"`
}

// RouteAttempt is one ordered upstream candidate in a resolved plan.
// APIKey is sensitive: carriers must never log it; it exists only so the
// transport can authenticate the pinned attempt.
type RouteAttempt struct {
	TargetID string `json:"target_id"`
	Protocol string `json:"protocol"`
	BaseURL  string `json:"base_url"`
	APIKey   string `json:"-"`
	Model    string `json:"model,omitempty"`
}

// RoutePlan is the ordered fallback chain for one gateway request.
type RoutePlan struct {
	RequestedModel string         `json:"requested_model,omitempty"`
	Attempts       []RouteAttempt `json:"attempts"`
}

// GatewayRequest is the transport-neutral application input for one gateway
// call: the handler validates wire/HTTP concerns (auth scope, bounded body,
// route lookup) then hands a DTO to the usecase. No net/http types here.
type GatewayRequest struct {
	Protocol  provider.Protocol
	Operation string
	Model     string
	Header    map[string][]string
	Body      []byte
}

// GatewayAttempt is one pinned cross-protocol attempt: the handler owns route
// resolution + fallback iteration (pre-commit only), the usecase owns the
// translate -> upstream -> translate-back step for this single attempt.
type GatewayAttempt struct {
	Protocol  provider.Protocol
	Operation string
	TargetID  string
	Target    provider.Protocol
	BaseURL   string
	APIKey    string
	Model     string
	Header    map[string][]string
	Body      []byte
}

// GatewayResult is the handler-side gateway output.
type GatewayResult struct {
	StatusCode int
	Header     map[string][]string
	Body       []byte
}

// BackgroundResponseState is the stored background Responses API payload.
type BackgroundResponseState struct {
	ID                 string
	Model              string
	Status             string
	PreviousResponseID string
	ConversationID     string
	Store              bool
	CreatedAt          int64
	ErrorMessage       string
}

// ProfileOptions configures an OAuth provider profile.
type ProfileOptions struct {
	ProviderID          string
	ClientID            string
	Scopes              []string
	AuthorizationURL    string
	TokenURL            string
	AuthorizationParams map[string]string
}
