package usecase

import (
	"context"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
)

type CatalogRepository interface {
	Load(context.Context) (domaincatalog.Snapshot, error)
	Replace(context.Context, domaincatalog.Snapshot) error
}
