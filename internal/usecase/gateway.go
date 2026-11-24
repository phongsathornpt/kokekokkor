package usecase

import (
	"context"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	"github.com/phongsathornpt/kokekokkor/internal/domain/entity"
)

// Gateway is the application boundary for cross-protocol gateway execution:
// resolve route -> translate via canonical IR -> upstream -> translate back.
// Streaming stays in handler transport (SSE framing + response commit); the
// usecase exposes buffered execution only.
type Gateway interface {
	Execute(context.Context, dto.GatewayRequest) (dto.UpstreamResponse, error)
	ExecuteAttempt(context.Context, dto.GatewayAttempt) (dto.UpstreamResponse, error)
}

// GatewayRouter resolves a routing plan without HTTP types.
type GatewayRouter interface {
	Resolve(context.Context, dto.RouteLookup) (dto.RoutePlan, error)
}

// GatewayUpstream executes one translated upstream call.
type GatewayUpstream interface {
	Do(context.Context, entity.Target, dto.UpstreamRequest) (dto.UpstreamResponse, error)
}
