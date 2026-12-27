package usecase

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
)

type resolverTokenRepo struct {
	tokens map[string]domainoauth.TokenSet
	puts   int
	gets   int
}

func (r *resolverTokenRepo) Put(_ context.Context, providerID string, tokens domainoauth.TokenSet) error {
	if r.tokens == nil {
		r.tokens = map[string]domainoauth.TokenSet{}
	}
	r.tokens[providerID] = tokens
	r.puts++
	return nil
}

func (r *resolverTokenRepo) Get(_ context.Context, providerID string) (domainoauth.TokenSet, error) {
	r.gets++
	tokens, ok := r.tokens[providerID]
	if !ok {
		return domainoauth.TokenSet{}, ErrTokenNotFound
	}
	return tokens, nil
}

type resolverRefresher struct {
	calls int
	want  domainoauth.Provider
	next  domainoauth.TokenSet
	err   error
}

func (r *resolverRefresher) Refresh(_ context.Context, provider domainoauth.Provider, current domainoauth.TokenSet) (domainoauth.TokenSet, error) {
	r.calls++
	r.want = provider
	if r.err != nil {
		return domainoauth.TokenSet{}, r.err
	}
	if current.RefreshToken == "" {
		return domainoauth.TokenSet{}, errors.New("missing refresh token")
	}
	return r.next, nil
}

func TestRuntimeTokenResolverUsesProviderRefreshLead(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	repo := &resolverTokenRepo{tokens: map[string]domainoauth.TokenSet{
		"device": {AccessToken: "old", RefreshToken: "rt", ExpiresAt: now.Add(3 * time.Minute)},
		"code":   {AccessToken: "code-old", RefreshToken: "rt-code", ExpiresAt: now.Add(3 * time.Minute)},
	}}
	refresher := &resolverRefresher{next: domainoauth.TokenSet{AccessToken: "new", RefreshToken: "rt-rotated", ExpiresAt: now.Add(time.Hour)}}
	providers := map[string]domainoauth.Provider{
		"device": {ID: "device", Flow: domainoauth.FlowDeviceCode, RefreshLead: 5 * time.Minute},
		"code":   {ID: "code", AuthorizationURL: "https://example.com/auth", TokenURL: "https://example.com/token"},
	}
	resolver := NewRuntimeTokenResolver(repo, refresher, providers)
	resolver.now = func() time.Time { return now }

	token, found, err := resolver.BearerToken(context.Background(), "device")
	if err != nil || !found || token != "new" {
		t.Fatalf("device token = (%q, %v, %v), want refreshed new token", token, found, err)
	}
	if refresher.calls != 1 || refresher.want.ID != "device" {
		t.Fatalf("refresh calls = %d provider = %+v", refresher.calls, refresher.want)
	}
	if repo.tokens["device"].RefreshToken != "rt-rotated" || repo.puts != 1 {
		t.Fatalf("rotated token not persisted: %+v puts=%d", repo.tokens["device"], repo.puts)
	}

	// Authorization-code providers keep the default one-minute skew.
	token, found, err = resolver.BearerToken(context.Background(), "code")
	if err != nil || !found || token != "code-old" {
		t.Fatalf("code token = (%q, %v, %v), want unrefreshed token", token, found, err)
	}
	if refresher.calls != 1 {
		t.Fatalf("authorization-code provider refreshed within default skew: calls=%d", refresher.calls)
	}
}

func TestRuntimeTokenResolverMissingTokenAndReconnectRequired(t *testing.T) {
	repo := &resolverTokenRepo{}
	resolver := NewRuntimeTokenResolver(repo, &resolverRefresher{}, map[string]domainoauth.Provider{})
	token, found, err := resolver.BearerToken(context.Background(), "opencode-go")
	if err != nil || found || token != "" {
		t.Fatalf("missing token = (%q, %v, %v), want not found without error", token, found, err)
	}

	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	repo.tokens = map[string]domainoauth.TokenSet{
		"opencode-go": {AccessToken: "expired", RefreshToken: "revoked", ExpiresAt: now.Add(-time.Minute)},
	}
	refresher := &resolverRefresher{err: fmt.Errorf("refresh: %w", domainoauth.ErrReconnectRequired)}
	resolver = NewRuntimeTokenResolver(repo, refresher, map[string]domainoauth.Provider{
		"opencode-go": {ID: "opencode-go", Flow: domainoauth.FlowDeviceCode},
	})
	resolver.now = func() time.Time { return now }
	_, _, err = resolver.BearerToken(context.Background(), "opencode-go")
	if !errors.Is(err, domainoauth.ErrReconnectRequired) {
		t.Fatalf("refresh error = %v, want ErrReconnectRequired", err)
	}
	if refresher.calls != 1 || repo.puts != 0 {
		t.Fatalf("reconnect error path calls=%d puts=%d", refresher.calls, repo.puts)
	}
}

func TestRuntimeTokenResolverCachesFreshToken(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	repo := &resolverTokenRepo{tokens: map[string]domainoauth.TokenSet{
		"code": {AccessToken: "tok-1", ExpiresAt: now.Add(time.Hour)},
	}}
	resolver := NewRuntimeTokenResolver(repo, &resolverRefresher{}, map[string]domainoauth.Provider{
		"code": {ID: "code"},
	})
	resolver.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		tok, found, err := resolver.BearerToken(context.Background(), "code")
		if err != nil || !found || tok != "tok-1" {
			t.Fatalf("call %d = (%q, %v, %v)", i, tok, found, err)
		}
	}
	if repo.gets != 1 {
		t.Fatalf("expected 1 repo Get for cached token, got %d", repo.gets)
	}

	resolver.Invalidate("code")
	repo.tokens["code"] = domainoauth.TokenSet{AccessToken: "tok-2", ExpiresAt: now.Add(time.Hour)}
	tok, found, err := resolver.BearerToken(context.Background(), "code")
	if err != nil || !found || tok != "tok-2" || repo.gets != 2 {
		t.Fatalf("after invalidate = (%q, %v, %v) gets=%d", tok, found, err, repo.gets)
	}

	// Advancing past cacheTTL reloads from the repo.
	now = now.Add(defaultTokenCacheTTL + time.Second)
	repo.tokens["code"] = domainoauth.TokenSet{AccessToken: "tok-3", ExpiresAt: now.Add(time.Hour)}
	tok, found, err = resolver.BearerToken(context.Background(), "code")
	if err != nil || !found || tok != "tok-3" || repo.gets != 3 {
		t.Fatalf("after ttl = (%q, %v, %v) gets=%d", tok, found, err, repo.gets)
	}
}
