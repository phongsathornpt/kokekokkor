package usecase

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
)

const (
	defaultRefreshSkew   = time.Minute
	defaultTokenCacheTTL = 10 * time.Second
)

var ErrTokenNotFound = domainoauth.ErrTokenNotFound

type Refresher interface {
	Refresh(context.Context, domainoauth.Provider, domainoauth.TokenSet) (domainoauth.TokenSet, error)
}

type RuntimeTokenResolver struct {
	tokens    TokenRepository
	refresher Refresher
	providers map[string]domainoauth.Provider
	now       func() time.Time
	skew      time.Duration
	cacheTTL  time.Duration

	cacheMu sync.RWMutex
	cache   map[string]cachedOAuthToken

	locksMu sync.Mutex
	locks   map[string]chan struct{}
}

type cachedOAuthToken struct {
	tokens   domainoauth.TokenSet
	cachedAt time.Time
}

func (c cachedOAuthToken) valid(now time.Time, ttl, skew time.Duration) bool {
	if now.Sub(c.cachedAt) >= ttl {
		return false
	}
	return c.tokens.ExpiresAt.IsZero() || now.Add(skew).Before(c.tokens.ExpiresAt)
}

func NewRuntimeTokenResolver(tokens TokenRepository, refresher Refresher, providers map[string]domainoauth.Provider) *RuntimeTokenResolver {
	copied := make(map[string]domainoauth.Provider, len(providers))
	for id, provider := range providers {
		copied[id] = provider
	}
	return &RuntimeTokenResolver{
		tokens: tokens, refresher: refresher, providers: copied,
		now: time.Now, skew: defaultRefreshSkew, cacheTTL: defaultTokenCacheTTL,
	}
}

// Invalidate drops any cached access token for providerID so the next
// BearerToken call reloads from persistent storage.
func (r *RuntimeTokenResolver) Invalidate(providerID string) {
	if r == nil {
		return
	}
	r.cacheMu.Lock()
	delete(r.cache, providerID)
	r.cacheMu.Unlock()
}

func (r *RuntimeTokenResolver) cachedToken(providerID string) (string, bool) {
	if r.cacheTTL <= 0 {
		return "", false
	}
	r.cacheMu.RLock()
	entry, ok := r.cache[providerID]
	r.cacheMu.RUnlock()
	if !ok {
		return "", false
	}
	skew := r.skew
	if provider, ok := r.providers[providerID]; ok && provider.RefreshLead > 0 {
		skew = provider.RefreshLead
	}
	if !entry.valid(r.now().UTC(), r.cacheTTL, skew) {
		return "", false
	}
	return entry.tokens.AccessToken, true
}

func (r *RuntimeTokenResolver) storeCachedToken(providerID string, tokens domainoauth.TokenSet) {
	if r.cacheTTL <= 0 {
		return
	}
	r.cacheMu.Lock()
	if r.cache == nil {
		r.cache = make(map[string]cachedOAuthToken)
	}
	r.cache[providerID] = cachedOAuthToken{tokens: tokens, cachedAt: r.now().UTC()}
	r.cacheMu.Unlock()
}

func (r *RuntimeTokenResolver) BearerToken(ctx context.Context, providerID string) (string, bool, error) {
	if r == nil || r.tokens == nil {
		return "", false, nil
	}

	// Skip SQLite + AES-GCM lookups for providers that have no configured
	// OAuth profile.
	if _, isOAuth := r.providers[providerID]; !isOAuth {
		return "", false, nil
	}

	if accessToken, ok := r.cachedToken(providerID); ok {
		return accessToken, true, nil
	}

	tokens, found, err := r.loadTokens(ctx, providerID)
	if err != nil || !found {
		return "", false, err
	}
	if r.fresh(providerID, tokens) {
		r.storeCachedToken(providerID, tokens)
		return tokens.AccessToken, true, nil
	}

	// Refresh under a per-provider lock so concurrent requests for the same
	// provider share one refresh instead of stampeding the token endpoint.
	// Providers never block each other, and waiting callers respect ctx
	// cancellation.
	lock := r.lockFor(providerID)
	select {
	case lock <- struct{}{}:
		defer func() { <-lock }()
	case <-ctx.Done():
		return "", false, ctx.Err()
	}

	tokens, found, err = r.loadTokens(ctx, providerID)
	if err != nil || !found {
		return "", false, err
	}
	if r.fresh(providerID, tokens) {
		r.storeCachedToken(providerID, tokens)
		return tokens.AccessToken, true, nil
	}

	provider, ok := r.providers[providerID]
	if !ok {
		return "", false, fmt.Errorf("OAuth provider profile %q is not configured", providerID)
	}
	if tokens.RefreshToken == "" {
		return "", false, fmt.Errorf("OAuth token for %q expired without a refresh token", providerID)
	}
	if r.refresher == nil {
		return "", false, fmt.Errorf("OAuth refresher is not configured")
	}
	refreshed, err := r.refresher.Refresh(ctx, provider, tokens)
	if err != nil {
		return "", false, fmt.Errorf("refresh OAuth token for %q: %w", providerID, err)
	}
	if refreshed.AccessToken == "" {
		return "", false, fmt.Errorf("OAuth refresh for %q returned no access token", providerID)
	}
	if refreshed.RefreshToken == "" {
		refreshed.RefreshToken = tokens.RefreshToken
	}
	if refreshed.Scope == "" {
		refreshed.Scope = tokens.Scope
	}
	if refreshed.TokenType == "" {
		refreshed.TokenType = tokens.TokenType
	}
	if err := r.tokens.Put(ctx, providerID, refreshed); err != nil {
		return "", false, fmt.Errorf("persist refreshed OAuth token for %q: %w", providerID, err)
	}
	r.storeCachedToken(providerID, refreshed)
	return refreshed.AccessToken, true, nil
}

func (r *RuntimeTokenResolver) lockFor(providerID string) chan struct{} {
	r.locksMu.Lock()
	defer r.locksMu.Unlock()
	if r.locks == nil {
		r.locks = make(map[string]chan struct{})
	}
	lock, ok := r.locks[providerID]
	if !ok {
		lock = make(chan struct{}, 1)
		r.locks[providerID] = lock
	}
	return lock
}

func (r *RuntimeTokenResolver) loadTokens(ctx context.Context, providerID string) (domainoauth.TokenSet, bool, error) {
	tokens, err := r.tokens.Get(ctx, providerID)
	if errors.Is(err, ErrTokenNotFound) {
		return domainoauth.TokenSet{}, false, nil
	}
	if err != nil {
		return domainoauth.TokenSet{}, false, fmt.Errorf("load OAuth token set for %q: %w", providerID, err)
	}
	if tokens.AccessToken == "" {
		return domainoauth.TokenSet{}, false, fmt.Errorf("OAuth token set for %q has no access token", providerID)
	}
	return tokens, true, nil
}

func (r *RuntimeTokenResolver) fresh(providerID string, tokens domainoauth.TokenSet) bool {
	skew := r.skew
	if provider, ok := r.providers[providerID]; ok && provider.RefreshLead > 0 {
		skew = provider.RefreshLead
	}
	return tokens.ExpiresAt.IsZero() || r.now().UTC().Add(skew).Before(tokens.ExpiresAt)
}
