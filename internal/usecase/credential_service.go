package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/phongsathornpt/kokekokkor/internal/domain/credential"
)

var ErrReadOnly = errors.New("credential store is read only")

type CredentialRuntimeApply func(context.Context, map[string]string) error

type CredentialService struct {
	mu         sync.RWMutex
	repository CredentialRepository
	values     map[string]string
	apply      CredentialRuntimeApply
}

func NewCredentialService(repository CredentialRepository, initial map[string]string) *CredentialService {
	return &CredentialService{repository: repository, values: cloneValues(initial)}
}

func (s *CredentialService) SetRuntimeApply(apply CredentialRuntimeApply) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apply = apply
}

func (s *CredentialService) Editable() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.repository != nil && s.apply != nil
}

func (s *CredentialService) Snapshot() map[string]string {
	if s == nil {
		return map[string]string{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneValues(s.values)
}

func (s *CredentialService) HasAPIKey(providerID string) bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.values[strings.TrimSpace(providerID)] != ""
}

func (s *CredentialService) ForgetProvider(providerID string) {
	if s == nil {
		return
	}
	providerID = strings.TrimSpace(providerID)
	if providerID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.values, providerID)
}

func (s *CredentialService) SetAPIKey(ctx context.Context, providerID, value string) error {
	providerID = strings.TrimSpace(providerID)
	value = strings.TrimSpace(value)
	if providerID == "" {
		return fmt.Errorf("credential provider ID must not be empty")
	}
	if value == "" {
		return fmt.Errorf("API key must not be empty")
	}
	return s.update(ctx, providerID, &value)
}

func (s *CredentialService) DeleteAPIKey(ctx context.Context, providerID string) error {
	providerID = strings.TrimSpace(providerID)
	if providerID == "" {
		return fmt.Errorf("credential provider ID must not be empty")
	}
	return s.update(ctx, providerID, nil)
}

func (s *CredentialService) update(ctx context.Context, providerID string, value *string) error {
	if s == nil {
		return ErrReadOnly
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.repository == nil {
		return ErrReadOnly
	}
	if s.apply == nil {
		return fmt.Errorf("credential runtime apply is not configured")
	}

	current := cloneValues(s.values)
	next := cloneValues(current)
	oldValue, hadOld := current[providerID]
	ref := credential.Ref{ProviderID: providerID, Kind: credential.KindAPIKey}

	var err error
	if value == nil {
		delete(next, providerID)
		err = s.repository.Delete(ctx, ref)
	} else {
		next[providerID] = *value
		err = s.repository.Put(ctx, ref, []byte(*value))
	}
	if err != nil {
		return err
	}
	if err := s.apply(ctx, cloneValues(next)); err != nil {
		rollbackErr := s.rollback(ctx, ref, hadOld, oldValue)
		if rollbackErr != nil {
			return fmt.Errorf("apply runtime credentials: %w; rollback persistence: %w", err, rollbackErr)
		}
		return fmt.Errorf("apply runtime credentials: %w", err)
	}
	s.values = next
	return nil
}

func (s *CredentialService) rollback(ctx context.Context, ref credential.Ref, hadOld bool, oldValue string) error {
	if hadOld {
		return s.repository.Put(ctx, ref, []byte(oldValue))
	}
	return s.repository.Delete(ctx, ref)
}

func cloneValues(source map[string]string) map[string]string {
	cloned := make(map[string]string, len(source))
	for providerID, value := range source {
		cloned[providerID] = value
	}
	return cloned
}
