package usecase

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/responsestate"
)

// ResponseStateService is the application service in front of response and
// conversation persistence. The transport layer depends on it instead of
// holding a responsestate.Store, so no handler-owned type carries a handle that
// can read or write stored responses directly.
//
// Scope is persistence only: deciding what to store, which retention window
// applies, and how history is bounded stays with the caller that owns that
// policy. The service resolves the fallback store and normalises the two
// invariants both stores share (a non-empty response id and conversation id).
type ResponseStateService struct {
	store responsestate.Store
}

// NewResponseStateService builds the service over store. A nil store selects the
// in-memory implementation, which is what a deployment without a database gets.
func NewResponseStateService(store responsestate.Store) *ResponseStateService {
	if store == nil {
		store = newMemoryResponseStateStore()
	}
	return &ResponseStateService{store: store}
}

func (s *ResponseStateService) LoadResponse(ctx context.Context, id string) (responsestate.Record, error) {
	return s.store.LoadResponse(ctx, id)
}

func (s *ResponseStateService) SaveResponse(ctx context.Context, id string, record responsestate.Record) error {
	if id == "" {
		return fmt.Errorf("response state id must not be empty")
	}
	return s.store.SaveResponse(ctx, id, record)
}

func (s *ResponseStateService) DeleteResponse(ctx context.Context, id string) error {
	return s.store.DeleteResponse(ctx, id)
}

func (s *ResponseStateService) LoadConversation(ctx context.Context, id string) (responsestate.Conversation, error) {
	return s.store.LoadConversation(ctx, id)
}

func (s *ResponseStateService) SaveConversation(ctx context.Context, conversation responsestate.Conversation) error {
	if conversation.ID == "" {
		return fmt.Errorf("conversation id must not be empty")
	}
	return s.store.SaveConversation(ctx, conversation)
}

func (s *ResponseStateService) DeleteConversation(ctx context.Context, id string) error {
	return s.store.DeleteConversation(ctx, id)
}

const (
	maxMemoryResponses       = 1024
	maxMemoryConversations   = 1024
	maxMemoryStateBytes      = 128 << 20
	memoryStateSweepInterval = 64
)

// memoryResponseStateStore is the fallback used when no database is configured.
// It honours the same contract as the SQLite store, including retention, and
// enforces entry-count and approximate byte caps so memory stays bounded.
type memoryResponseStateStore struct {
	mu                sync.RWMutex
	responses         map[string]responsestate.Record
	responseBytes     map[string]int
	conversations     map[string]responsestate.Conversation
	conversationBytes map[string]int
	conversationExp   map[string]time.Time
	totalBytes        int
	writesSinceSweep  int
	now               func() time.Time
}

func newMemoryResponseStateStore() *memoryResponseStateStore {
	return &memoryResponseStateStore{
		responses:         make(map[string]responsestate.Record),
		responseBytes:     make(map[string]int),
		conversations:     make(map[string]responsestate.Conversation),
		conversationBytes: make(map[string]int),
		conversationExp:   make(map[string]time.Time),
		now:               time.Now,
	}
}

func (s *memoryResponseStateStore) LoadResponse(_ context.Context, id string) (responsestate.Record, error) {
	now := s.now()
	s.mu.RLock()
	record, ok := s.responses[id]
	expired := ok && !record.ExpiresAt.IsZero() && now.After(record.ExpiresAt)
	s.mu.RUnlock()
	if !ok {
		return responsestate.Record{}, responsestate.ErrNotFound
	}
	if expired {
		s.mu.Lock()
		if current, exists := s.responses[id]; exists && !current.ExpiresAt.IsZero() && s.now().After(current.ExpiresAt) {
			s.deleteResponseLocked(id)
		}
		s.mu.Unlock()
		return responsestate.Record{}, responsestate.ErrNotFound
	}
	record.Messages = responsestate.CloneMessages(record.Messages)
	record.Payload = append([]byte(nil), record.Payload...)
	return record, nil
}

func (s *memoryResponseStateStore) SaveResponse(_ context.Context, id string, record responsestate.Record) error {
	if id == "" {
		return fmt.Errorf("response state id must not be empty")
	}
	now := s.now()
	record.Messages = responsestate.CloneMessages(record.Messages)
	record.Payload = append([]byte(nil), record.Payload...)
	if record.ExpiresAt.IsZero() {
		record.ExpiresAt = now.Add(responsestate.DefaultRetention)
	}
	size := estimateRecordBytes(record)
	if size > maxMemoryStateBytes {
		return fmt.Errorf("response state %q exceeds in-memory limit of %d bytes", id, maxMemoryStateBytes)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.writesSinceSweep++
	if s.writesSinceSweep >= memoryStateSweepInterval ||
		len(s.responses) >= maxMemoryResponses ||
		s.totalBytes+size > maxMemoryStateBytes {
		s.pruneExpiredLocked(now)
		s.writesSinceSweep = 0
	}
	if _, exists := s.responses[id]; exists {
		s.deleteResponseLocked(id)
	}
	for len(s.responses) >= maxMemoryResponses {
		if !s.evictOldestResponseLocked() {
			break
		}
	}
	for s.totalBytes+size > maxMemoryStateBytes {
		if !s.evictOldestResponseLocked() && !s.evictOldestConversationLocked() {
			break
		}
	}
	s.responses[id] = record
	s.responseBytes[id] = size
	s.totalBytes += size
	return nil
}

func (s *memoryResponseStateStore) DeleteResponse(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.responses[id]; !ok {
		return responsestate.ErrNotFound
	}
	s.deleteResponseLocked(id)
	return nil
}

func (s *memoryResponseStateStore) LoadConversation(_ context.Context, id string) (responsestate.Conversation, error) {
	now := s.now()
	s.mu.RLock()
	conversation, ok := s.conversations[id]
	exp := s.conversationExp[id]
	expired := ok && !exp.IsZero() && now.After(exp)
	s.mu.RUnlock()
	if !ok {
		return responsestate.Conversation{}, responsestate.ErrNotFound
	}
	if expired {
		s.mu.Lock()
		if currentExp := s.conversationExp[id]; !currentExp.IsZero() && s.now().After(currentExp) {
			s.deleteConversationLocked(id)
		}
		s.mu.Unlock()
		return responsestate.Conversation{}, responsestate.ErrNotFound
	}
	conversation.Messages = responsestate.CloneMessages(conversation.Messages)
	conversation.Metadata = responsestate.CloneMetadata(conversation.Metadata)
	return conversation, nil
}

func (s *memoryResponseStateStore) SaveConversation(_ context.Context, conversation responsestate.Conversation) error {
	if conversation.ID == "" {
		return fmt.Errorf("conversation id must not be empty")
	}
	now := s.now()
	conversation.Messages = responsestate.CloneMessages(conversation.Messages)
	conversation.Metadata = responsestate.CloneMetadata(conversation.Metadata)
	size := estimateConversationBytes(conversation)
	if size > maxMemoryStateBytes {
		return fmt.Errorf("conversation %q exceeds in-memory limit of %d bytes", conversation.ID, maxMemoryStateBytes)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.writesSinceSweep++
	if s.writesSinceSweep >= memoryStateSweepInterval ||
		len(s.conversations) >= maxMemoryConversations ||
		s.totalBytes+size > maxMemoryStateBytes {
		s.pruneExpiredLocked(now)
		s.writesSinceSweep = 0
	}
	if _, exists := s.conversations[conversation.ID]; exists {
		s.deleteConversationLocked(conversation.ID)
	}
	for len(s.conversations) >= maxMemoryConversations {
		if !s.evictOldestConversationLocked() {
			break
		}
	}
	for s.totalBytes+size > maxMemoryStateBytes {
		if !s.evictOldestConversationLocked() && !s.evictOldestResponseLocked() {
			break
		}
	}
	s.conversations[conversation.ID] = conversation
	s.conversationBytes[conversation.ID] = size
	s.conversationExp[conversation.ID] = now.Add(responsestate.DefaultRetention)
	s.totalBytes += size
	return nil
}

func (s *memoryResponseStateStore) DeleteConversation(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.conversations[id]; !ok {
		return responsestate.ErrNotFound
	}
	s.deleteConversationLocked(id)
	return nil
}

func (s *memoryResponseStateStore) deleteResponseLocked(id string) {
	s.totalBytes -= s.responseBytes[id]
	if s.totalBytes < 0 {
		s.totalBytes = 0
	}
	delete(s.responses, id)
	delete(s.responseBytes, id)
}

func (s *memoryResponseStateStore) deleteConversationLocked(id string) {
	s.totalBytes -= s.conversationBytes[id]
	if s.totalBytes < 0 {
		s.totalBytes = 0
	}
	delete(s.conversations, id)
	delete(s.conversationBytes, id)
	delete(s.conversationExp, id)
}

func (s *memoryResponseStateStore) pruneExpiredLocked(now time.Time) {
	for id, record := range s.responses {
		if !record.ExpiresAt.IsZero() && now.After(record.ExpiresAt) {
			s.deleteResponseLocked(id)
		}
	}
	for id, exp := range s.conversationExp {
		if !exp.IsZero() && now.After(exp) {
			s.deleteConversationLocked(id)
		}
	}
}

func (s *memoryResponseStateStore) evictOldestResponseLocked() bool {
	var oldestID string
	var oldestExp time.Time
	for id, record := range s.responses {
		if oldestID == "" || record.ExpiresAt.Before(oldestExp) || (record.ExpiresAt.Equal(oldestExp) && id < oldestID) {
			oldestID = id
			oldestExp = record.ExpiresAt
		}
	}
	if oldestID == "" {
		return false
	}
	s.deleteResponseLocked(oldestID)
	return true
}

func (s *memoryResponseStateStore) evictOldestConversationLocked() bool {
	var oldestID string
	var oldestExp time.Time
	for id := range s.conversations {
		exp := s.conversationExp[id]
		if oldestID == "" || exp.Before(oldestExp) || (exp.Equal(oldestExp) && id < oldestID) {
			oldestID = id
			oldestExp = exp
		}
	}
	if oldestID == "" {
		return false
	}
	s.deleteConversationLocked(oldestID)
	return true
}

func estimateRecordBytes(record responsestate.Record) int {
	size := len(record.Payload) + len(record.Status) + 128
	if encoded, err := responsestate.MarshalMessages(record.Messages); err == nil {
		size += len(encoded)
	}
	return size
}

func estimateConversationBytes(conversation responsestate.Conversation) int {
	size := len(conversation.ID) + 128
	if encoded, err := responsestate.MarshalMessages(conversation.Messages); err == nil {
		size += len(encoded)
	}
	for k, v := range conversation.Metadata {
		size += len(k) + len(v) + 16
	}
	return size
}
