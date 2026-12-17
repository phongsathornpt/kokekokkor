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

// memoryResponseStateStore is the fallback used when no database is configured.
// It honours the same contract as the SQLite store, including retention:
// expired responses disappear on read rather than accumulating.
type memoryResponseStateStore struct {
	mu            sync.RWMutex
	responses     map[string]responsestate.Record
	conversations map[string]responsestate.Conversation
}

func newMemoryResponseStateStore() *memoryResponseStateStore {
	return &memoryResponseStateStore{
		responses:     make(map[string]responsestate.Record),
		conversations: make(map[string]responsestate.Conversation),
	}
}

func (s *memoryResponseStateStore) LoadResponse(_ context.Context, id string) (responsestate.Record, error) {
	s.mu.RLock()
	record, ok := s.responses[id]
	expired := ok && !record.ExpiresAt.IsZero() && time.Now().After(record.ExpiresAt)
	s.mu.RUnlock()
	if !ok {
		return responsestate.Record{}, responsestate.ErrNotFound
	}
	if expired {
		s.mu.Lock()
		delete(s.responses, id)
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
	record.Messages = responsestate.CloneMessages(record.Messages)
	record.Payload = append([]byte(nil), record.Payload...)
	if record.ExpiresAt.IsZero() {
		record.ExpiresAt = time.Now().Add(responsestate.DefaultRetention)
	}
	s.mu.Lock()
	s.responses[id] = record
	s.mu.Unlock()
	return nil
}

func (s *memoryResponseStateStore) DeleteResponse(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.responses[id]; !ok {
		return responsestate.ErrNotFound
	}
	delete(s.responses, id)
	return nil
}

func (s *memoryResponseStateStore) LoadConversation(_ context.Context, id string) (responsestate.Conversation, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	conversation, ok := s.conversations[id]
	if !ok {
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
	conversation.Messages = responsestate.CloneMessages(conversation.Messages)
	conversation.Metadata = responsestate.CloneMetadata(conversation.Metadata)
	s.mu.Lock()
	s.conversations[conversation.ID] = conversation
	s.mu.Unlock()
	return nil
}

func (s *memoryResponseStateStore) DeleteConversation(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.conversations[id]; !ok {
		return responsestate.ErrNotFound
	}
	delete(s.conversations, id)
	return nil
}
