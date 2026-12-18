package usecase

import (
	"context"

	"github.com/phongsathornpt/kokekokkor/internal/domain/credential"
)

var ErrNotFound = credential.ErrNotFound

type CredentialRepository interface {
	Get(context.Context, credential.Ref) ([]byte, error)
	Put(context.Context, credential.Ref, []byte) error
	Delete(context.Context, credential.Ref) error
}
