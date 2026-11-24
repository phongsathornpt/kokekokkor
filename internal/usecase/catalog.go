package usecase

import (
	"context"

	"github.com/phongsathornpt/kokekokkor/internal/domain/entity"
)

// Catalog is the application boundary for provider catalog management.
type Catalog interface {
	Load(context.Context) (entity.Snapshot, error)
	CreateProvider(context.Context, entity.Provider) error
	UpdateProvider(context.Context, string, entity.Provider) error
	DeleteProvider(context.Context, string) error
	SetProviderEnabled(context.Context, string, bool) error
	SetDefault(context.Context, entity.Protocol, string) error
	SetRoute(context.Context, string, []entity.RouteTarget) error
	DeleteRoute(context.Context, string) error
}
