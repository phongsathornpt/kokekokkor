package usecase

import (
	"context"
	"fmt"
	"strings"
	"time"

	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
)

const (
	defaultDeviceExpiresIn = 10 * time.Minute
	defaultDeviceInterval  = 5 * time.Second
	minDeviceInterval      = time.Second
	maxDeviceInterval      = time.Minute
	maxDeviceExpiresIn     = 10 * time.Minute
	slowDownIncrement      = 5 * time.Second
)

// DeviceOAuthService owns the pending device-login lifecycle and persists the
// minted token set through the same encrypted token repository as the
// authorization-code flow.
type DeviceOAuthService struct {
	flows    DeviceFlowRepository
	client   DeviceClient
	tokens   TokenRepository
	profiles map[string]domainoauth.Provider
	now      func() time.Time
}

func NewDeviceOAuthService(flows DeviceFlowRepository, client DeviceClient, tokens TokenRepository, profiles map[string]domainoauth.Provider) *DeviceOAuthService {
	copied := make(map[string]domainoauth.Provider, len(profiles))
	for id, provider := range profiles {
		if provider.EffectiveFlow() == domainoauth.FlowDeviceCode {
			copied[id] = provider
		}
	}
	return &DeviceOAuthService{
		flows:    flows,
		client:   client,
		tokens:   tokens,
		profiles: copied,
		now:      time.Now,
	}
}

func (s *DeviceOAuthService) Supports(providerID string) bool {
	if s == nil {
		return false
	}
	_, ok := s.profiles[providerID]
	return ok
}

func (s *DeviceOAuthService) Start(ctx context.Context, providerID, sessionID string) (domainoauth.DeviceAuthorization, error) {
	provider, err := s.deviceProvider(providerID)
	if err != nil {
		return domainoauth.DeviceAuthorization{}, err
	}
	if strings.TrimSpace(sessionID) == "" {
		return domainoauth.DeviceAuthorization{}, fmt.Errorf("admin session is required for device login")
	}
	if s.flows == nil || s.client == nil || s.tokens == nil {
		return domainoauth.DeviceAuthorization{}, fmt.Errorf("OAuth device service dependencies are not configured")
	}
	code, err := s.client.RequestDeviceCode(ctx, provider)
	if err != nil {
		return domainoauth.DeviceAuthorization{}, fmt.Errorf("request OAuth device code: %w", err)
	}
	if strings.TrimSpace(code.DeviceCode) == "" || strings.TrimSpace(code.UserCode) == "" ||
		strings.TrimSpace(code.VerificationURI) == "" || strings.TrimSpace(code.VerificationURIComplete) == "" {
		return domainoauth.DeviceAuthorization{}, fmt.Errorf("OAuth device code response is incomplete")
	}
	expiresIn := code.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = defaultDeviceExpiresIn
	}
	if expiresIn > maxDeviceExpiresIn {
		expiresIn = maxDeviceExpiresIn
	}
	interval := clampDeviceInterval(code.Interval)
	flowID, err := GenerateState()
	if err != nil {
		return domainoauth.DeviceAuthorization{}, err
	}
	now := s.now().UTC()
	pending := domainoauth.PendingDeviceAuthorization{
		FlowID:                  flowID,
		SessionID:               sessionID,
		ProviderID:              provider.ID,
		DeviceCode:              code.DeviceCode,
		UserCode:                code.UserCode,
		VerificationURI:         code.VerificationURI,
		VerificationURIComplete: code.VerificationURIComplete,
		Interval:                interval,
		NextPollAt:              now.Add(interval),
		CreatedAt:               now,
		ExpiresAt:               now.Add(expiresIn),
	}
	if err := s.flows.Put(ctx, pending); err != nil {
		return domainoauth.DeviceAuthorization{}, fmt.Errorf("store OAuth device flow: %w", err)
	}
	return domainoauth.DeviceAuthorization{
		FlowID:                  flowID,
		UserCode:                code.UserCode,
		VerificationURI:         code.VerificationURI,
		VerificationURIComplete: code.VerificationURIComplete,
		ExpiresAt:               pending.ExpiresAt,
		PollInterval:            interval,
	}, nil
}

func (s *DeviceOAuthService) Poll(ctx context.Context, providerID, sessionID, flowID string) (domainoauth.DevicePollResult, error) {
	provider, err := s.deviceProvider(providerID)
	if err != nil {
		return domainoauth.DevicePollResult{}, err
	}
	if s.flows == nil || s.client == nil || s.tokens == nil {
		return domainoauth.DevicePollResult{}, fmt.Errorf("OAuth device service dependencies are not configured")
	}
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(flowID) == "" {
		return domainoauth.DevicePollResult{}, ErrDeviceFlowNotFound
	}
	pending, err := s.flows.Get(ctx, flowID, sessionID)
	if err != nil {
		return domainoauth.DevicePollResult{}, err
	}
	if pending.ProviderID != provider.ID {
		return domainoauth.DevicePollResult{}, ErrDeviceFlowNotFound
	}
	now := s.now().UTC()
	if now.Before(pending.NextPollAt) {
		return pendingDeviceResult(pending, false), nil
	}

	result, pollErr := s.client.PollDeviceToken(ctx, provider, pending.DeviceCode)
	if pollErr != nil {
		return s.reschedule(ctx, pending, now, pendingDeviceResult(pending, true))
	}

	switch result.Status {
	case domainoauth.DeviceTokenPending:
		return s.reschedule(ctx, pending, now, pendingDeviceResult(pending, false))
	case domainoauth.DeviceTokenSlowDown:
		pending.Interval = clampDeviceInterval(pending.Interval + slowDownIncrement)
		return s.reschedule(ctx, pending, now, pendingDeviceResult(pending, false))
	case domainoauth.DeviceTokenTransient:
		return s.reschedule(ctx, pending, now, pendingDeviceResult(pending, true))
	case domainoauth.DeviceTokenError:
		_ = s.flows.Delete(ctx, flowID, sessionID)
		code := safeDeviceErrorCode(result.ErrorCode)
		if code == "" {
			code = "device_login_failed"
		}
		return domainoauth.DevicePollResult{State: domainoauth.DevicePollError, ErrorCode: code}, nil
	case domainoauth.DeviceTokenSuccess:
		tokens := result.TokenSet
		if strings.TrimSpace(tokens.AccessToken) == "" {
			_ = s.flows.Delete(ctx, flowID, sessionID)
			return domainoauth.DevicePollResult{}, fmt.Errorf("OAuth device token response did not contain an access token")
		}
		if strings.TrimSpace(tokens.RefreshToken) == "" {
			_ = s.flows.Delete(ctx, flowID, sessionID)
			return domainoauth.DevicePollResult{}, fmt.Errorf("OAuth device token response did not contain a refresh token")
		}
		if err := s.tokens.Put(ctx, provider.ID, tokens); err != nil {
			_ = s.flows.Delete(ctx, flowID, sessionID)
			return domainoauth.DevicePollResult{}, fmt.Errorf("persist OAuth token set: %w", err)
		}
		_ = s.flows.Delete(ctx, flowID, sessionID)
		return domainoauth.DevicePollResult{
			State: domainoauth.DevicePollConnected,
			Email: tokens.Email,
		}, nil
	default:
		_ = s.flows.Delete(ctx, flowID, sessionID)
		return domainoauth.DevicePollResult{State: domainoauth.DevicePollError, ErrorCode: "device_login_failed"}, nil
	}
}

func (s *DeviceOAuthService) Cancel(ctx context.Context, sessionID, flowID string) error {
	if s == nil || s.flows == nil {
		return nil
	}
	return s.flows.Delete(ctx, flowID, sessionID)
}

func (s *DeviceOAuthService) CancelProvider(ctx context.Context, providerID string) error {
	if s == nil || s.flows == nil {
		return nil
	}
	return s.flows.DeleteProvider(ctx, providerID)
}

func pendingDeviceResult(pending domainoauth.PendingDeviceAuthorization, transient bool) domainoauth.DevicePollResult {
	return domainoauth.DevicePollResult{
		State:                   domainoauth.DevicePollPending,
		PollInterval:            pending.Interval,
		Transient:               transient,
		UserCode:                pending.UserCode,
		VerificationURIComplete: pending.VerificationURIComplete,
	}
}

func (s *DeviceOAuthService) reschedule(ctx context.Context, pending domainoauth.PendingDeviceAuthorization, now time.Time, result domainoauth.DevicePollResult) (domainoauth.DevicePollResult, error) {
	pending.NextPollAt = now.Add(pending.Interval)
	if err := s.flows.Update(ctx, pending); err != nil {
		if err == ErrDeviceFlowExpired || err == ErrDeviceFlowNotFound {
			return domainoauth.DevicePollResult{State: domainoauth.DevicePollError, ErrorCode: "flow_expired"}, nil
		}
		return domainoauth.DevicePollResult{}, fmt.Errorf("update OAuth device flow: %w", err)
	}
	return result, nil
}

func (s *DeviceOAuthService) deviceProvider(providerID string) (domainoauth.Provider, error) {
	provider, ok := s.profiles[providerID]
	if !ok {
		return domainoauth.Provider{}, ErrOAuthProviderNotDevice
	}
	if err := provider.Validate(); err != nil {
		return domainoauth.Provider{}, err
	}
	return provider, nil
}

func clampDeviceInterval(interval time.Duration) time.Duration {
	if interval < minDeviceInterval {
		return defaultDeviceInterval
	}
	if interval > maxDeviceInterval {
		return maxDeviceInterval
	}
	return interval
}

func safeDeviceErrorCode(value string) string {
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
