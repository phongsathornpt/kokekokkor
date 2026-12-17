package oauth

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// ErrReconnectRequired reports that a provider rejected a refresh grant and
// the operator must reconnect the account.
var ErrReconnectRequired = errors.New("OAuth reconnect required")

// ErrTokenNotFound reports that no stored token set exists for a provider.
var ErrTokenNotFound = errors.New("OAuth token not found")

// Flow identifies the OAuth authorization grant the provider uses.
type Flow string

const (
	FlowAuthorizationCode Flow = "authorization_code"
	FlowDeviceCode        Flow = "device_code"
)

type Provider struct {
	ID                  string
	AuthorizationURL    string
	TokenURL            string
	DeviceCodeURL       string
	ClientID            string
	ClientSecret        string
	Scopes              []string
	AuthorizationParams map[string]string
	PostExchangeKind    string
	Flow                Flow
	DeviceScopeOrg      bool
	RefreshLead         time.Duration
	UserAgent           string
}

func (p Provider) EffectiveFlow() Flow {
	if p.Flow == "" {
		return FlowAuthorizationCode
	}
	return p.Flow
}

func (p Provider) Validate() error {
	if strings.TrimSpace(p.ID) == "" {
		return fmt.Errorf("OAuth provider ID must not be empty")
	}
	if strings.TrimSpace(p.ClientID) == "" {
		return fmt.Errorf("OAuth provider %q client ID must not be empty", p.ID)
	}
	if p.EffectiveFlow() == FlowDeviceCode {
		for _, candidate := range []struct{ name, raw string }{
			{"device code URL", p.DeviceCodeURL},
			{"token URL", p.TokenURL},
		} {
			u, err := url.Parse(candidate.raw)
			if err != nil || u.Scheme != "https" || u.Host == "" {
				return fmt.Errorf("OAuth provider %q %s must be an absolute HTTPS URL", p.ID, candidate.name)
			}
		}
		return nil
	}
	for _, candidate := range []struct{ name, raw string }{
		{"authorization URL", p.AuthorizationURL},
		{"token URL", p.TokenURL},
	} {
		u, err := url.Parse(candidate.raw)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("OAuth provider %q %s must be an absolute HTTPS URL", p.ID, candidate.name)
		}
	}
	return nil
}

type PendingAuthorization struct {
	ProviderID   string
	State        string
	CodeVerifier string
	RedirectURI  string
	CreatedAt    time.Time
	ExpiresAt    time.Time
}

type Authorization struct {
	URL       string
	ExpiresAt time.Time
}

// DeviceAuthorization is the browser-facing data for a device-code login.
// DeviceCode stays server-side and is never part of this shape.
type DeviceAuthorization struct {
	FlowID                  string
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	ExpiresAt               time.Time
	PollInterval            time.Duration
}

// PendingDeviceAuthorization is the server-side state for one device-code
// login. DeviceCode is secret material and must not be logged or rendered.
type PendingDeviceAuthorization struct {
	FlowID                  string
	SessionID               string
	ProviderID              string
	DeviceCode              string
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	Interval                time.Duration
	NextPollAt              time.Time
	CreatedAt               time.Time
	ExpiresAt               time.Time
}

// DeviceCode is the upstream device-authorization response mapped into the
// application domain.
type DeviceCode struct {
	DeviceCode              string
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	ExpiresIn               time.Duration
	Interval                time.Duration
}

type DeviceTokenStatus string

const (
	DeviceTokenPending   DeviceTokenStatus = "pending"
	DeviceTokenSlowDown  DeviceTokenStatus = "slow_down"
	DeviceTokenSuccess   DeviceTokenStatus = "success"
	DeviceTokenError     DeviceTokenStatus = "error"
	DeviceTokenTransient DeviceTokenStatus = "transient"
)

// DeviceTokenResult is one token-endpoint poll result. TokenSet is populated
// only on success.
type DeviceTokenResult struct {
	Status    DeviceTokenStatus
	ErrorCode string
	TokenSet  TokenSet
}

// DevicePollState is the outcome of one admin poll request.
type DevicePollState string

const (
	DevicePollPending   DevicePollState = "pending"
	DevicePollConnected DevicePollState = "connected"
	DevicePollError     DevicePollState = "error"
)

// DevicePollResult is what the device flow service returns to the admin edge.
// It intentionally carries no access or refresh tokens.
type DevicePollResult struct {
	State                   DevicePollState
	ErrorCode               string
	Email                   string
	PollInterval            time.Duration
	Transient               bool
	UserCode                string
	VerificationURIComplete string
}

type TokenSet struct {
	AccessToken  string
	RefreshToken string
	TokenType    string
	Scope        string
	Email        string
	ProjectID    string
	ExpiresAt    time.Time
}
