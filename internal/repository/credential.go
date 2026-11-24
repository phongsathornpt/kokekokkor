package repository

import (
	"context"

	"github.com/phongsathornpt/kokekokkor/internal/domain/entity"
)

// Credential persists sealed credential envelopes.
type Credential interface {
	Get(context.Context, entity.CredentialRef) ([]byte, error)
	Put(context.Context, entity.CredentialRef, []byte) error
	Delete(context.Context, entity.CredentialRef) error
}
