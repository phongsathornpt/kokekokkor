package usecase

import (
	"context"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
)

// Proxy is the application boundary for translated upstream calls.
type Proxy interface {
	Do(context.Context, dto.UpstreamRequest) (dto.UpstreamResponse, error)
}
