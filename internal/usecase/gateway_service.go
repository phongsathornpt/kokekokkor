package usecase

import (
	"context"
	"errors"
	"fmt"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	"github.com/phongsathornpt/kokekokkor/internal/domain/entity"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

var (
	ErrGatewayTranslatorNotConfigured = errors.New("gateway translator is not configured")
	ErrGatewayUpstreamNotConfigured   = errors.New("gateway upstream is not configured")
)

// GatewayService executes one pinned cross-protocol gateway attempt on
// transport-neutral DTOs: translate -> upstream -> translate back. The handler
// owns route resolution and pre-commit fallback iteration.
type GatewayService struct {
	translator GatewayTranslator
	upstream   GatewayUpstream
}

// NewGatewayService wires the gateway application service. All collaborators
// are transport-neutral; HTTP/SSE framing stays in handler.
func NewGatewayService(translator GatewayTranslator, upstream GatewayUpstream) *GatewayService {
	return &GatewayService{translator: translator, upstream: upstream}
}

// GatewayTranslator converts between the client wire body and the upstream
// wire body via the canonical IR. Implementations live behind handler codecs;
// the interface carries only DTO/bytes so usecase stays net/http-free.
type GatewayTranslator interface {
	// TranslateRequest decodes the client body, maps it to the upstream
	// protocol, and returns the upstream path + encoded body.
	TranslateRequest(ctx context.Context, source, target provider.Protocol, operation, model string, body []byte) (dto.UpstreamRequest, error)
	// TranslateResponse maps the upstream body back to the client protocol.
	TranslateResponse(ctx context.Context, source, target provider.Protocol, operation string, body []byte) ([]byte, error)
	// Supports reports whether source->target translation exists for the
	// operation, so the service can fail fast with a compatibility error
	// before touching the network.
	Supports(source, target provider.Protocol, operation string) bool
}

// ExecuteAttempt runs one pinned cross-protocol attempt: translate the
// handler-validated body to the target protocol, call upstream once, map the
// result back. Retry/fallback decisions stay with the handler (pre-commit
// only); the usecase never loops over the plan here.
func (s *GatewayService) ExecuteAttempt(ctx context.Context, attempt dto.GatewayAttempt) (dto.UpstreamResponse, error) {
	if s == nil || s.translator == nil {
		return dto.UpstreamResponse{}, ErrGatewayTranslatorNotConfigured
	}
	if s.upstream == nil {
		return dto.UpstreamResponse{}, ErrGatewayUpstreamNotConfigured
	}
	source := provider.Target{Protocol: attempt.Protocol}
	effectiveSource := source.EffectiveProtocol()
	target := entity.Target{ID: attempt.TargetID, Protocol: attempt.Target, BaseURL: attempt.BaseURL, APIKey: attempt.APIKey}
	if target.Protocol == "" {
		target.Protocol = provider.ProtocolOpenAI
	}
	if target.EffectiveProtocol() == effectiveSource {
		return dto.UpstreamResponse{}, fmt.Errorf("gateway attempt must be cross-protocol, got %s -> %s", effectiveSource, target.EffectiveProtocol())
	}
	if !s.translator.Supports(effectiveSource, target.EffectiveProtocol(), attempt.Operation) {
		return dto.UpstreamResponse{}, fmt.Errorf("unsupported operation %s %s -> %s", attempt.Operation, effectiveSource, target.EffectiveProtocol())
	}
	upstreamReq, err := s.translator.TranslateRequest(ctx, effectiveSource, target.EffectiveProtocol(), attempt.Operation, attempt.Model, attempt.Body)
	if err != nil {
		return dto.UpstreamResponse{}, err
	}
	upstreamReq.Header = attempt.Header
	response, err := s.upstream.Do(ctx, target, upstreamReq)
	if err != nil {
		return dto.UpstreamResponse{}, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, nil
	}
	translated, err := s.translator.TranslateResponse(ctx, effectiveSource, target.EffectiveProtocol(), attempt.Operation, response.Body)
	if err != nil {
		return dto.UpstreamResponse{}, err
	}
	response.Body = translated
	return response, nil
}
