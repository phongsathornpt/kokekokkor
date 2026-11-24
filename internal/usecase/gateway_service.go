package usecase

import (
	"context"
	"errors"
	"fmt"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	"github.com/phongsathornpt/kokekokkor/internal/domain/entity"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

// retryableStatus reports whether an upstream status permits route fallback.
// Mirrors the handler transport policy; duplicated here so the usecase owns
// the pre-commit fallback decision without importing net/http.
func retryableStatus(status int) bool {
	switch status {
	case 429, 500, 502, 503, 504, 529:
		return true
	default:
		return false
	}
}

var (
	ErrGatewayRouterNotConfigured     = errors.New("gateway router is not configured")
	ErrGatewayTranslatorNotConfigured = errors.New("gateway translator is not configured")
	ErrGatewayUpstreamNotConfigured   = errors.New("gateway upstream is not configured")
	ErrGatewayNoAttempt               = errors.New("all upstream attempts failed")
)

// GatewayService executes cross-protocol gateway calls on transport-neutral
// DTOs: resolve route -> translate -> upstream -> translate back, with
// ordered fallback for pre-commit failures only.
type GatewayService struct {
	router     GatewayRouter
	translator GatewayTranslator
	upstream   GatewayUpstream
}

// NewGatewayService wires the gateway application service. All collaborators
// are transport-neutral; HTTP/SSE framing stays in handler.
func NewGatewayService(router GatewayRouter, translator GatewayTranslator, upstream GatewayUpstream) *GatewayService {
	return &GatewayService{router: router, translator: translator, upstream: upstream}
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

func (s *GatewayService) Execute(ctx context.Context, request dto.GatewayRequest) (dto.UpstreamResponse, error) {
	if s == nil || s.router == nil {
		return dto.UpstreamResponse{}, ErrGatewayRouterNotConfigured
	}
	if s.translator == nil {
		return dto.UpstreamResponse{}, ErrGatewayTranslatorNotConfigured
	}
	if s.upstream == nil {
		return dto.UpstreamResponse{}, ErrGatewayUpstreamNotConfigured
	}
	plan, err := s.router.Resolve(ctx, dto.RouteLookup{
		Protocol:  string(request.Protocol),
		Operation: request.Operation,
		Model:     request.Model,
	})
	if err != nil {
		return dto.UpstreamResponse{}, err
	}
	if len(plan.Attempts) == 0 {
		return dto.UpstreamResponse{}, provider.ErrNoRoute
	}
	source := provider.Target{Protocol: request.Protocol}
	effectiveSource := source.EffectiveProtocol()
	var lastErr error
	for i, attempt := range plan.Attempts {
		allowFallback := i < len(plan.Attempts)-1
		target := entity.Target{
			ID:       attempt.TargetID,
			Protocol: provider.Protocol(attempt.Protocol),
			BaseURL:  attempt.BaseURL,
		}
		if target.Protocol == "" {
			target.Protocol = provider.ProtocolOpenAI
		}
		// Native same-protocol path is handler-owned (transparent proxy) and
		// never reaches the gateway service: handlers only delegate
		// cross-protocol attempts here after validating stream/operation.
		// A same-protocol attempt arriving here is a wiring bug; as the last
		// attempt surface it loudly instead of silently proxying.
		if target.EffectiveProtocol() == effectiveSource {
			lastErr = fmt.Errorf("gateway received same-protocol attempt %s -> %s (handler must use transparent proxy)", effectiveSource, target.EffectiveProtocol())
			if allowFallback {
				continue
			}
			return dto.UpstreamResponse{}, lastErr
		}
		if !s.translator.Supports(effectiveSource, target.EffectiveProtocol(), request.Operation) {
			translationErr := fmt.Errorf("unsupported operation %s %s -> %s", request.Operation, effectiveSource, target.EffectiveProtocol())
			if allowFallback {
				lastErr = translationErr
				continue
			}
			return dto.UpstreamResponse{}, translationErr
		}
		upstreamReq, err := s.translator.TranslateRequest(ctx, effectiveSource, target.EffectiveProtocol(), request.Operation, attempt.Model, request.Body)
		if err != nil {
			if allowFallback {
				lastErr = err
				continue
			}
			return dto.UpstreamResponse{}, err
		}
		upstreamReq.Header = request.Header
		response, err := s.upstream.Do(ctx, target, upstreamReq)
		if err != nil {
			lastErr = err
			if allowFallback {
				continue
			}
			return dto.UpstreamResponse{}, err
		}
		if retryableStatus(response.StatusCode) && allowFallback {
			lastErr = fmt.Errorf("retryable upstream status %d", response.StatusCode)
			continue
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return response, nil
		}
		translated, err := s.translator.TranslateResponse(ctx, effectiveSource, target.EffectiveProtocol(), request.Operation, response.Body)
		if err != nil {
			return dto.UpstreamResponse{}, err
		}
		response.Body = translated
		return response, nil
	}
	if lastErr == nil {
		lastErr = ErrGatewayNoAttempt
	}
	return dto.UpstreamResponse{}, lastErr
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
