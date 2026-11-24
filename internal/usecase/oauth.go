package usecase

import (
	"context"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	"github.com/phongsathornpt/kokekokkor/internal/domain/entity"
)

// OAuth is the application boundary for OAuth authorization flows.
type OAuth interface {
	Begin(context.Context, entity.OAuthProvider, string) (entity.Authorization, error)
	Complete(context.Context, entity.OAuthProvider, string, string, string) (entity.TokenSet, error)
	Exchange(context.Context, entity.OAuthProvider, dto.ExchangeRequest) (entity.TokenSet, error)
}
