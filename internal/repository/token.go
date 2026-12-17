package repository

import (
	"context"

	"github.com/phongsathornpt/kokekokkor/internal/domain/entity"
)

// Token persists OAuth token sets.
type Token interface {
	Put(context.Context, string, entity.TokenSet) error
	Get(context.Context, string) (entity.TokenSet, error)
}
