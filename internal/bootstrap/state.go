package bootstrap

import (
	"github.com/phongsathornpt/kokekokkor/internal/repository"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
)

// responseStateService adapts the optional catalog store into the application
// service the handler depends on.
//
// The nil check has to be on the concrete pointer, not on the interface the
// service takes: a (*repository.Store)(nil) stored in a responsestate.Store
// variable is a non-nil interface holding a nil pointer, so passing it straight
// through would defeat the service's in-memory fallback and every stored-response
// call would dereference nil. A database-less deployment (no KOKEKOKKOR_DATABASE_DSN)
// relies on that fallback, because resolveCatalog returns a nil *repository.Store.
func responseStateService(store *repository.Store) *usecase.ResponseStateService {
	if store == nil {
		return usecase.NewResponseStateService(nil)
	}
	return usecase.NewResponseStateService(store)
}
