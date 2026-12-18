package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
)

type fakeDeviceClient struct {
	code        domainoauth.DeviceCode
	codeErr     error
	pollResults []domainoauth.DeviceTokenResult
	pollErr     error
	pollCalls   int
	seenCodes   []string
}

func (f *fakeDeviceClient) RequestDeviceCode(context.Context, domainoauth.Provider) (domainoauth.DeviceCode, error) {
	if f.codeErr != nil {
		return domainoauth.DeviceCode{}, f.codeErr
	}
	return f.code, nil
}

func (f *fakeDeviceClient) PollDeviceToken(_ context.Context, _ domainoauth.Provider, deviceCode string) (domainoauth.DeviceTokenResult, error) {
	f.seenCodes = append(f.seenCodes, deviceCode)
	index := f.pollCalls
	f.pollCalls++
	if f.pollErr != nil {
		return domainoauth.DeviceTokenResult{}, f.pollErr
	}
	if index >= len(f.pollResults) {
		return domainoauth.DeviceTokenResult{Status: domainoauth.DeviceTokenPending}, nil
	}
	return f.pollResults[index], nil
}

type fakeDeviceTokenRepo struct {
	tokens map[string]domainoauth.TokenSet
	putErr error
}

func (f *fakeDeviceTokenRepo) Put(_ context.Context, providerID string, tokens domainoauth.TokenSet) error {
	if f.putErr != nil {
		return f.putErr
	}
	if f.tokens == nil {
		f.tokens = map[string]domainoauth.TokenSet{}
	}
	f.tokens[providerID] = tokens
	return nil
}

func (f *fakeDeviceTokenRepo) Get(_ context.Context, providerID string) (domainoauth.TokenSet, error) {
	tokens, ok := f.tokens[providerID]
	if !ok {
		return domainoauth.TokenSet{}, ErrTokenNotFound
	}
	return tokens, nil
}

func testDeviceProvider() domainoauth.Provider {
	return domainoauth.Provider{
		ID:            "opencode-go",
		ClientID:      "opencode-cli",
		Flow:          domainoauth.FlowDeviceCode,
		DeviceCodeURL: "https://opencode.ai/console/auth/device/code",
		TokenURL:      "https://opencode.ai/console/auth/device/token",
	}
}

func newTestDeviceService(t *testing.T, client *fakeDeviceClient, tokens *fakeDeviceTokenRepo) (*DeviceOAuthService, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	flows := NewMemoryDeviceFlowRepository()
	flows.now = func() time.Time { return now }
	service := NewDeviceOAuthService(flows, client, tokens, map[string]domainoauth.Provider{
		"opencode-go": testDeviceProvider(),
	})
	service.now = func() time.Time { return now }
	return service, &now
}

func TestDeviceOAuthLifecyclePendingSlowDownAndSuccess(t *testing.T) {
	client := &fakeDeviceClient{
		code: domainoauth.DeviceCode{
			DeviceCode:              "device-secret",
			UserCode:                "ABCD-EFGH",
			VerificationURI:         "https://opencode.ai/console/device",
			VerificationURIComplete: "https://opencode.ai/console/device?code=ABCD-EFGH",
			ExpiresIn:               10 * time.Minute,
			Interval:                5 * time.Second,
		},
		pollResults: []domainoauth.DeviceTokenResult{
			{Status: domainoauth.DeviceTokenPending},
			{Status: domainoauth.DeviceTokenSlowDown},
			{Status: domainoauth.DeviceTokenSuccess, TokenSet: domainoauth.TokenSet{
				AccessToken: "access-1", RefreshToken: "refresh-1", Email: "user@example.com",
				ExpiresAt: time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC),
			}},
		},
	}
	tokens := &fakeDeviceTokenRepo{}
	service, now := newTestDeviceService(t, client, tokens)

	started, err := service.Start(context.Background(), "opencode-go", "session-1")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if started.FlowID == "" || started.UserCode != "ABCD-EFGH" || started.VerificationURIComplete == "" {
		t.Fatalf("started = %+v", started)
	}
	if started.PollInterval != 5*time.Second {
		t.Fatalf("PollInterval = %s, want 5s", started.PollInterval)
	}

	// Polling before NextPollAt must not touch the upstream or burn a poll.
	pending, err := service.Poll(context.Background(), "opencode-go", "session-1", started.FlowID)
	if err != nil {
		t.Fatalf("early Poll: %v", err)
	}
	if pending.State != domainoauth.DevicePollPending || pending.UserCode != "ABCD-EFGH" || client.pollCalls != 0 {
		t.Fatalf("early poll = %+v calls=%d", pending, client.pollCalls)
	}

	*now = now.Add(5 * time.Second)
	pending, err = service.Poll(context.Background(), "opencode-go", "session-1", started.FlowID)
	if err != nil {
		t.Fatalf("pending Poll: %v", err)
	}
	if pending.State != domainoauth.DevicePollPending || pending.PollInterval != 5*time.Second || client.pollCalls != 1 {
		t.Fatalf("pending poll = %+v calls=%d", pending, client.pollCalls)
	}

	*now = now.Add(5 * time.Second)
	pending, err = service.Poll(context.Background(), "opencode-go", "session-1", started.FlowID)
	if err != nil {
		t.Fatalf("slow_down Poll: %v", err)
	}
	if pending.State != domainoauth.DevicePollPending || pending.PollInterval != 10*time.Second || client.pollCalls != 2 {
		t.Fatalf("slow_down poll = %+v calls=%d", pending, client.pollCalls)
	}

	*now = now.Add(9 * time.Second)
	if _, err := service.Poll(context.Background(), "opencode-go", "session-1", started.FlowID); err != nil {
		t.Fatalf("pre-slow_down Poll: %v", err)
	}
	if client.pollCalls != 2 {
		t.Fatalf("polled before slow_down interval elapsed: calls=%d", client.pollCalls)
	}

	*now = now.Add(time.Second)
	connected, err := service.Poll(context.Background(), "opencode-go", "session-1", started.FlowID)
	if err != nil {
		t.Fatalf("success Poll: %v", err)
	}
	if connected.State != domainoauth.DevicePollConnected || connected.Email != "user@example.com" {
		t.Fatalf("connected = %+v", connected)
	}
	if tokens.tokens["opencode-go"].RefreshToken != "refresh-1" {
		t.Fatalf("persisted tokens = %+v", tokens.tokens["opencode-go"])
	}
	if _, err := service.Poll(context.Background(), "opencode-go", "session-1", started.FlowID); !errors.Is(err, ErrDeviceFlowNotFound) {
		t.Fatalf("poll after success err = %v, want not found", err)
	}
}

func TestDeviceOAuthSessionBindingAndTerminalError(t *testing.T) {
	client := &fakeDeviceClient{
		code: domainoauth.DeviceCode{
			DeviceCode: "device-secret", UserCode: "CODE", VerificationURI: "https://opencode.ai/console/device",
			VerificationURIComplete: "https://opencode.ai/console/device", ExpiresIn: time.Minute, Interval: time.Second,
		},
		pollResults: []domainoauth.DeviceTokenResult{{Status: domainoauth.DeviceTokenError, ErrorCode: "access_denied"}},
	}
	service, now := newTestDeviceService(t, client, &fakeDeviceTokenRepo{})
	started, err := service.Start(context.Background(), "opencode-go", "session-1")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := service.Poll(context.Background(), "opencode-go", "session-2", started.FlowID); !errors.Is(err, ErrDeviceFlowNotFound) {
		t.Fatalf("other session poll err = %v", err)
	}
	*now = now.Add(2 * time.Second)
	result, err := service.Poll(context.Background(), "opencode-go", "session-1", started.FlowID)
	if err != nil {
		t.Fatalf("terminal Poll: %v", err)
	}
	if result.State != domainoauth.DevicePollError || result.ErrorCode != "access_denied" {
		t.Fatalf("result = %+v", result)
	}
	if _, err := service.Poll(context.Background(), "opencode-go", "session-1", started.FlowID); !errors.Is(err, ErrDeviceFlowNotFound) {
		t.Fatalf("flow survived terminal error: %v", err)
	}
}

func TestDeviceOAuthTransientAndExpired(t *testing.T) {
	client := &fakeDeviceClient{
		code: domainoauth.DeviceCode{
			DeviceCode: "device-secret", UserCode: "CODE", VerificationURI: "https://opencode.ai/console/device",
			VerificationURIComplete: "https://opencode.ai/console/device", ExpiresIn: 20 * time.Second, Interval: time.Second,
		},
		pollResults: []domainoauth.DeviceTokenResult{{Status: domainoauth.DeviceTokenTransient}},
	}
	service, now := newTestDeviceService(t, client, &fakeDeviceTokenRepo{})
	started, err := service.Start(context.Background(), "opencode-go", "session-1")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	*now = now.Add(time.Second)
	result, err := service.Poll(context.Background(), "opencode-go", "session-1", started.FlowID)
	if err != nil {
		t.Fatalf("transient Poll: %v", err)
	}
	if result.State != domainoauth.DevicePollPending || !result.Transient {
		t.Fatalf("transient result = %+v", result)
	}
	*now = now.Add(30 * time.Second)
	if _, err := service.Poll(context.Background(), "opencode-go", "session-1", started.FlowID); !errors.Is(err, ErrDeviceFlowExpired) {
		t.Fatalf("expired Poll err = %v, want expired", err)
	}
}

func TestMemoryDeviceFlowRepositoryBoundsAndSingleActive(t *testing.T) {
	repo := NewMemoryDeviceFlowRepository()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	repo.now = func() time.Time { return now }
	repo.maxItems = 2
	ctx := context.Background()
	base := domainoauth.PendingDeviceAuthorization{CreatedAt: now, ExpiresAt: now.Add(time.Minute), Interval: time.Second}
	first := base
	first.FlowID, first.SessionID, first.ProviderID = "flow-1", "sess-1", "p"
	if err := repo.Put(ctx, first); err != nil {
		t.Fatal(err)
	}
	replacement := base
	replacement.FlowID, replacement.SessionID, replacement.ProviderID = "flow-2", "sess-1", "p"
	if err := repo.Put(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Get(ctx, "flow-1", "sess-1"); !errors.Is(err, ErrDeviceFlowNotFound) {
		t.Fatalf("old flow survived same session/provider insert: %v", err)
	}
	third := base
	third.FlowID, third.SessionID, third.ProviderID = "flow-3", "sess-2", "p"
	if err := repo.Put(ctx, third); err != nil {
		t.Fatal(err)
	}
	fourth := base
	fourth.FlowID, fourth.SessionID, fourth.ProviderID = "flow-4", "sess-3", "p"
	if err := repo.Put(ctx, fourth); err != nil {
		t.Fatal(err)
	}
	repo.mu.Lock()
	count := len(repo.items)
	repo.mu.Unlock()
	if count > 2 {
		t.Fatalf("repository grew past maxItems: %d", count)
	}
}

func TestDeviceOAuthCapsDeviceFlowLifetime(t *testing.T) {
	client := &fakeDeviceClient{code: domainoauth.DeviceCode{
		DeviceCode: "device-secret", UserCode: "CODE", VerificationURI: "https://opencode.ai/console/device",
		VerificationURIComplete: "https://opencode.ai/console/device", ExpiresIn: time.Hour, Interval: 5 * time.Second,
	}}
	service, now := newTestDeviceService(t, client, &fakeDeviceTokenRepo{})
	started, err := service.Start(context.Background(), "opencode-go", "session-1")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !started.ExpiresAt.Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("ExpiresAt = %s, want %s", started.ExpiresAt, now.Add(10*time.Minute))
	}
}

func TestOAuthServiceRejectsDeviceProfileInAuthorizationCodeFlow(t *testing.T) {
	service := NewOAuthService(nil, nil, nil)
	if _, err := service.Begin(context.Background(), testDeviceProvider(), "https://gateway.example.com/oauth/callback"); err == nil {
		t.Fatal("Begin accepted a device-code provider")
	}
	if _, err := service.Complete(context.Background(), testDeviceProvider(), "state", "code", "https://gateway.example.com/oauth/callback"); err == nil {
		t.Fatal("Complete accepted a device-code provider")
	}
}
