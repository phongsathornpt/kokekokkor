package repository

import (
	"context"

	"github.com/phongsathornpt/kokekokkor/internal/domain/entity"
)

// Catalog persists the provider catalog snapshot.
type Catalog interface {
	Load(context.Context) (entity.Snapshot, error)
	Replace(context.Context, entity.Snapshot) error
}
