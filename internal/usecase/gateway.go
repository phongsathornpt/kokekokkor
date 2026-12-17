package usecase

import (
	"context"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	"github.com/phongsathornpt/kokekokkor/internal/domain/entity"
)

// GatewayUpstream executes one translated upstream call.
type GatewayUpstream interface {
	Do(context.Context, entity.Target, dto.UpstreamRequest) (dto.UpstreamResponse, error)
}
