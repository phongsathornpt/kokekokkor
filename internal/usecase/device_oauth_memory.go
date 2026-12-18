package usecase

import (
	"context"
	"sync"
	"time"

	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
)

const maxPendingDeviceFlows = 256

// MemoryDeviceFlowRepository keeps pending device logins in process memory.
// Restarting the gateway cancels an in-flight login; persisted tokens live in
// the encrypted credential store.
type MemoryDeviceFlowRepository struct {
	mu       sync.Mutex
	items    map[string]domainoauth.PendingDeviceAuthorization
	now      func() time.Time
	maxItems int
}

func NewMemoryDeviceFlowRepository() *MemoryDeviceFlowRepository {
	return &MemoryDeviceFlowRepository{
		items:    make(map[string]domainoauth.PendingDeviceAuthorization),
		now:      time.Now,
		maxItems: maxPendingDeviceFlows,
	}
}

func (r *MemoryDeviceFlowRepository) Put(_ context.Context, pending domainoauth.PendingDeviceAuthorization) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now().UTC()
	r.pruneExpiredLocked(now)
	// One active device login per admin session and provider.
	for flowID, existing := range r.items {
		if existing.SessionID == pending.SessionID && existing.ProviderID == pending.ProviderID {
			delete(r.items, flowID)
		}
	}
	if _, exists := r.items[pending.FlowID]; !exists && r.maxItems > 0 && len(r.items) >= r.maxItems {
		r.evictOldestLocked()
	}
	r.items[pending.FlowID] = pending
	return nil
}

func (r *MemoryDeviceFlowRepository) Get(_ context.Context, flowID, sessionID string) (domainoauth.PendingDeviceAuthorization, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pending, ok := r.items[flowID]
	if !ok || pending.SessionID != sessionID {
		return domainoauth.PendingDeviceAuthorization{}, ErrDeviceFlowNotFound
	}
	if !pending.ExpiresAt.IsZero() && !r.now().UTC().Before(pending.ExpiresAt) {
		delete(r.items, flowID)
		return domainoauth.PendingDeviceAuthorization{}, ErrDeviceFlowExpired
	}
	return pending, nil
}

func (r *MemoryDeviceFlowRepository) Update(_ context.Context, pending domainoauth.PendingDeviceAuthorization) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	existing, ok := r.items[pending.FlowID]
	if !ok || existing.SessionID != pending.SessionID {
		return ErrDeviceFlowNotFound
	}
	if !existing.ExpiresAt.IsZero() && !r.now().UTC().Before(existing.ExpiresAt) {
		delete(r.items, pending.FlowID)
		return ErrDeviceFlowExpired
	}
	r.items[pending.FlowID] = pending
	return nil
}

func (r *MemoryDeviceFlowRepository) Delete(_ context.Context, flowID, sessionID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.items[flowID]; ok && existing.SessionID == sessionID {
		delete(r.items, flowID)
	}
	return nil
}

func (r *MemoryDeviceFlowRepository) DeleteProvider(_ context.Context, providerID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for flowID, pending := range r.items {
		if pending.ProviderID == providerID {
			delete(r.items, flowID)
		}
	}
	return nil
}

func (r *MemoryDeviceFlowRepository) pruneExpiredLocked(now time.Time) {
	for flowID, pending := range r.items {
		if !pending.ExpiresAt.IsZero() && !now.Before(pending.ExpiresAt) {
			delete(r.items, flowID)
		}
	}
}

func (r *MemoryDeviceFlowRepository) evictOldestLocked() {
	oldestID := ""
	var oldestCreated time.Time
	for flowID, pending := range r.items {
		if oldestID == "" || pending.CreatedAt.Before(oldestCreated) || pending.CreatedAt.Equal(oldestCreated) && flowID < oldestID {
			oldestID = flowID
			oldestCreated = pending.CreatedAt
		}
	}
	if oldestID != "" {
		delete(r.items, oldestID)
	}
}
