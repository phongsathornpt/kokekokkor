package repository

import (
	"context"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/credential"
	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
)

type Catalog interface {
	Load(context.Context) (domaincatalog.Snapshot, error)
	Replace(context.Context, domaincatalog.Snapshot) error
}

type Credential interface {
	Get(context.Context, credential.Ref) ([]byte, error)
	Put(context.Context, credential.Ref, []byte) error
	Delete(context.Context, credential.Ref) error
}

type Token interface {
	Put(context.Context, string, domainoauth.TokenSet) error
	Get(context.Context, string) (domainoauth.TokenSet, error)
}
