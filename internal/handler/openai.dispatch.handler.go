package handler

// openai.dispatch.handler.go — OpenAI entrypoint and per-upstream
// dispatch: ServeHTTP, the route-plan attempt loop, the native fast-path
// attempt, and the cross-protocol attempt helpers that pick a translator
// per upstream protocol.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

// The OpenAI dispatch surface: ServeHTTP routing, the route-plan attempt loop,
// the native fast path, and the per-upstream attempt helpers that pick and
// drive a translator for a cross-protocol target. Codecs live in the sibling
// openai.codec / openai.stream / openai.responses / openai.realtime files.
type OpenAIHandler struct {
	router             provider.Router
	forwarder          Forwarder
	translator         OpenAITranslator
	realtimeTranslator RealtimeCrossProtocolTranslator
	gateway            GatewayExecutor
}

// GatewayExecutor is the thin transport-neutral gateway boundary the handler
// validates against (validate -> usecase -> respond). Implemented by
// usecase.GatewayService via handler adapters; optional for legacy tests.
// The handler owns route resolution + fallback iteration; the usecase owns
// the single-attempt translate -> upstream -> translate-back step.
type GatewayExecutor interface {
	ExecuteAttempt(context.Context, dto.GatewayAttempt) (dto.GatewayResult, error)
}

// WithGateway attaches a gateway executor (validate -> usecase -> respond).
// When absent, handlers keep the legacy direct-translator path.
func (h *OpenAIHandler) WithGateway(gateway GatewayExecutor) *OpenAIHandler {
	h.gateway = gateway
	return h
}
func NewOpenAIHandler(router provider.Router, forwarder Forwarder, realtime RealtimeCrossProtocolTranslator, translators ...OpenAITranslator) *OpenAIHandler {
	handler := &OpenAIHandler{router: router, forwarder: forwarder, realtimeTranslator: realtime}
	if len(translators) != 0 {
		handler.translator = translators[0]
	}
	return handler
}
func (h *OpenAIHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/v1/responses/") {
		if h.serveStoredResponse(w, r) {
			return
		}
	}

	if strings.HasPrefix(r.URL.Path, "/v1/conversations") {
		if h.serveConversation(w, r) {
			return
		}
	}

	model, ok := cachedRequestModel(r.Context())
	if !ok {
		model = openaiRequestModel(r)
	}
	plan, hasPlan := cachedRoutePlan(r.Context(), provider.ProtocolOpenAI, model)
	var err error
	if !hasPlan {
		plan, err = h.router.Resolve(r.Context(), provider.Request{
			Protocol: provider.ProtocolOpenAI,
			Model:    model,
		})
	}
	if err != nil {
		status := http.StatusBadGateway
		code := "routing_error"
		if errors.Is(err, provider.ErrNoRoute) {
			status = http.StatusServiceUnavailable
			code = "no_route"
		}
		writeOpenAIError(w, status, code, err.Error())
		return
	}
	if len(plan.Attempts) == 0 {
		writeOpenAIError(w, http.StatusServiceUnavailable, "no_route", provider.ErrNoRoute.Error())
		return
	}

	if isRealtimeWebSocketRequest(r) {
		h.serveRealtimeWebSocket(w, r, plan, model)
		return
	}

	// Preserve the transparent fast path: one OpenAI-compatible target and no
	// alias means no full-body buffering or JSON re-encoding.
	if len(plan.Attempts) == 1 &&
		plan.Attempts[0].Target.EffectiveProtocol() == provider.ProtocolOpenAI &&
		plan.Attempts[0].Model == model {
		if err := h.forwarder.ServeHTTPTo(w, r, plan.Attempts[0].Target, false); err != nil {
			writeOpenAIError(w, http.StatusBadGateway, "upstream_error", err.Error())
		}
		return
	}

	body, err := ReplayBody(r)
	if err != nil {
		if errors.Is(err, ErrReplayBodyTooLarge) {
			writeOpenAIError(w, http.StatusRequestEntityTooLarge, "request_too_large", err.Error())
			return
		}
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	h.serveUpstreamAttempts(w, r, plan, model, body)
}

// serveUpstreamAttempts iterates the route plan and forwards each attempt.
// Native OpenAI targets keep the transparent fast path; cross-protocol
// attempts delegate to per-upstream handlers. Returning means the response
// was committed exactly once; falling through means try the next attempt.
func (h *OpenAIHandler) serveUpstreamAttempts(w http.ResponseWriter, r *http.Request, plan provider.Plan, model string, body []byte) {
	var lastErr error
	for i, attempt := range plan.Attempts {
		allowFallback := i < len(plan.Attempts)-1

		switch attempt.Target.EffectiveProtocol() {
		case provider.ProtocolOpenAI:
			done, attemptErr := h.serveNativeAttempt(w, r, attempt, body, model, allowFallback)
			if done {
				return
			}
			if attemptErr != nil {
				lastErr = attemptErr
				continue
			}
		case provider.ProtocolAnthropic:
			done, attemptErr := h.serveAnthropicAttempt(w, r, body, attempt, allowFallback)
			if done {
				return
			}
			if attemptErr != nil {
				lastErr = attemptErr
				continue
			}
		case provider.ProtocolGemini:
			done, attemptErr := h.serveGeminiAttempt(w, r, body, attempt, allowFallback)
			if done {
				return
			}
			if attemptErr != nil {
				lastErr = attemptErr
				continue
			}
		default:
			lastErr = fmt.Errorf("unsupported upstream protocol %q", attempt.Target.Protocol)
		}
	}

	if lastErr == nil {
		lastErr = errors.New("all upstream attempts failed")
	}
	writeOpenAIError(w, http.StatusBadGateway, "upstream_error", lastErr.Error())
}

// serveNativeAttempt forwards to a same-protocol OpenAI upstream, rewriting
// only the top-level model alias. It reports done=true when the response was
// committed (including invalid-request errors). A non-nil error is always a
// pre-commit failure: ServeHTTPTo returns nil once headers are committed.
func (h *OpenAIHandler) serveNativeAttempt(w http.ResponseWriter, r *http.Request, attempt provider.Attempt, body []byte, model string, allowFallback bool) (bool, error) {
	attemptBody := body
	if attempt.Model != model {
		rewritten, err := RewriteTopLevelModel(body, attempt.Model)
		if err != nil {
			writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return true, nil
		}
		attemptBody = rewritten
	}
	if err := h.forwarder.ServeHTTPTo(w, CloneWithBody(r, attemptBody), attempt.Target, allowFallback); err != nil {
		return false, err
	}
	return true, nil
}
func writeOpenAIError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    code,
			"code":    code,
		},
	})
}

// OpenAITranslator is the translator surface used by OpenAIHandler.
type OpenAITranslator interface {
	openaiCrossProtocolTranslator
	geminiChatCrossProtocolTranslator
	geminiChatStreamCrossProtocolTranslator
	geminiResponsesCrossProtocolTranslator
	geminiResponsesStreamCrossProtocolTranslator
	StoredResponseManager
	ConversationManager
}
type OpenAICompatProxy struct {
	Proxy
}

func NewOpenAICompatProxyWithBearerTokenResolver(logger *slog.Logger, bearerTokens BearerTokenResolver) *OpenAICompatProxy {
	return &OpenAICompatProxy{Proxy: *NewProxy(Options{
		Logger:          logger,
		Label:           "OpenAI-compatible",
		StripHeaders:    []string{"Authorization"},
		ApplyCredential: openaicompatApplyCredential,
	}, bearerTokens)}
}
func openaicompatApplyCredential(req *http.Request, bearerToken string, target provider.Target) {
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
		return
	}
	if target.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+target.APIKey)
	}
}

// OpenAI error codes: translation failures share one classification for every
// upstream; per-upstream response codes tag the failing leg for fallback logs.
var openaiOpenAITranslationCodes = ErrorCodes{
	Response:    "translation_error",
	Request:     "invalid_request",
	Unsupported: "unsupported_feature",
}
var openaiAnthropicResponseCodes = ErrorCodes{
	Upstream: "upstream_error",
	Label:    "Anthropic",
}
var openaiGeminiResponseCodes = ErrorCodes{
	Upstream: "upstream_error",
	Label:    "Gemini",
}

type ConversationManager interface {
	HandleConversation(context.Context, string, string, []byte) (int, []byte, bool, error)
}
type StoredResponseManager interface {
	HandleStoredResponse(context.Context, string, string) (int, []byte, bool, error)
}
type openaiCrossProtocolTranslator interface {
	OpenAIChatToAnthropic(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamCallResponse, error)
	OpenAIChatToAnthropicStream(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamStreamResponse, error)
	OpenAIResponsesToAnthropic(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamCallResponse, error)
	OpenAIResponsesToAnthropicStream(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamStreamResponse, error)
}
type geminiChatCrossProtocolTranslator interface {
	OpenAIChatToGemini(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamCallResponse, error)
}
type geminiChatStreamCrossProtocolTranslator interface {
	OpenAIChatToGeminiStream(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamStreamResponse, error)
}
type geminiResponsesCrossProtocolTranslator interface {
	OpenAIResponsesToGemini(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamCallResponse, error)
}
type geminiResponsesStreamCrossProtocolTranslator interface {
	OpenAIResponsesToGeminiStream(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamStreamResponse, error)
}

func (h *OpenAIHandler) serveAnthropicAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	if h.translator == nil {
		return false, errors.New("cross-protocol translator is not configured")
	}
	if r.Method != http.MethodPost {
		return h.unsupportedAnthropicOperation(w, r, allowFallback)
	}

	switch r.URL.Path {
	case "/v1/chat/completions":
		return h.serveAnthropicChatAttempt(w, r, body, attempt, allowFallback)
	case "/v1/responses":
		return h.serveAnthropicResponsesAttempt(w, r, body, attempt, allowFallback)
	default:
		return h.unsupportedAnthropicOperation(w, r, allowFallback)
	}
}
func (h *OpenAIHandler) unsupportedAnthropicOperation(w http.ResponseWriter, r *http.Request, allowFallback bool) (bool, error) {
	return h.unsupportedUpstreamOperation(w, r, allowFallback, "Anthropic")
}
func openaiHandleCrossProtocolError(w http.ResponseWriter, err error, allowFallback bool) (bool, error) {
	return HandleTranslationError(w, err, allowFallback, openaiOpenAITranslationCodes, writeOpenAIError)
}

// serveGatewayBuffered validates the buffered cross-protocol attempt, sends a
// transport-neutral call to the gateway usecase, then writes the usecase
// result as the HTTP response (validate -> usecase -> respond).
func (h *OpenAIHandler) serveGatewayBuffered(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool, codes ErrorCodes) (bool, error) {
	return serveGatewayBuffered(w, r, body, attempt, allowFallback, codes, provider.ProtocolOpenAI, h.gateway, openaiHandleCrossProtocolError, writeOpenAIError)
}
func (h *OpenAIHandler) serveGeminiAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	if r.Method != http.MethodPost {
		return h.unsupportedGeminiOperation(w, r, allowFallback)
	}

	switch r.URL.Path {
	case "/v1/chat/completions":
		return h.serveGeminiChatAttempt(w, r, body, attempt, allowFallback)
	case "/v1/responses":
		return h.serveGeminiResponsesAttempt(w, r, body, attempt, allowFallback)
	default:
		return h.unsupportedGeminiOperation(w, r, allowFallback)
	}
}
func (h *OpenAIHandler) unsupportedGeminiOperation(w http.ResponseWriter, r *http.Request, allowFallback bool) (bool, error) {
	return h.unsupportedUpstreamOperation(w, r, allowFallback, "Gemini")
}

// unsupportedUpstreamOperation rejects an OpenAI operation with no mapping on
// the named upstream. Pre-commit fallback gets a CompatibilityError; the last
// attempt writes unsupported_feature and commits the response.
func (h *OpenAIHandler) unsupportedUpstreamOperation(w http.ResponseWriter, r *http.Request, allowFallback bool, upstream string) (bool, error) {
	err := llm.CompatibilityError{
		Feature: "operation",
		Reason:  fmt.Sprintf("OpenAI operation %s %s has no %s translation yet", r.Method, r.URL.Path, upstream),
	}
	if allowFallback {
		return false, err
	}
	writeOpenAIError(w, http.StatusBadRequest, "unsupported_feature", err.Error())
	return true, nil
}

// POST /v1/chat/completions: cross-protocol attempts to Anthropic and Gemini
// upstreams, buffered and streaming.
func (h *OpenAIHandler) serveAnthropicChatAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	stream, err := ChatRequestStreams(body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true, nil
	}
	if stream {
		return h.serveAnthropicChatStreamAttempt(w, r, body, attempt, allowFallback)
	}
	if h.gateway != nil && attempt.Target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return h.serveGatewayBuffered(w, r, body, attempt, allowFallback, openaiAnthropicResponseCodes)
	}
	response, err := h.translator.OpenAIChatToAnthropic(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, openaiAnthropicResponseCodes, writeOpenAIError)
}
func (h *OpenAIHandler) serveAnthropicChatStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.OpenAIChatToAnthropicStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedStreamResponse(w, response, allowFallback, openaiAnthropicResponseCodes, writeOpenAIError)
}
func (h *OpenAIHandler) serveGeminiChatAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	stream, err := ChatRequestStreams(body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true, nil
	}
	if stream {
		return h.serveGeminiChatStreamAttempt(w, r, body, attempt, allowFallback)
	}
	return h.serveGeminiChatBufferedAttempt(w, r, body, attempt, allowFallback)
}
func (h *OpenAIHandler) serveGeminiChatStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	translator, ok := h.translator.(geminiChatStreamCrossProtocolTranslator)
	if !ok {
		return false, errors.New("Gemini Chat stream translator is not configured")
	}
	response, err := translator.OpenAIChatToGeminiStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedStreamResponse(w, response, allowFallback, openaiGeminiResponseCodes, writeOpenAIError)
}
func (h *OpenAIHandler) serveGeminiChatBufferedAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	if h.gateway != nil && attempt.Target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return h.serveGatewayBuffered(w, r, body, attempt, allowFallback, openaiGeminiResponseCodes)
	}
	translator, ok := h.translator.(geminiChatCrossProtocolTranslator)
	if !ok {
		return false, errors.New("Gemini Chat cross-protocol translator is not configured")
	}
	response, err := translator.OpenAIChatToGemini(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, openaiGeminiResponseCodes, writeOpenAIError)
}

// POST /v1/responses: cross-protocol attempts to Anthropic and Gemini
// upstreams, buffered and streaming.
func (h *OpenAIHandler) serveAnthropicResponsesAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	stream, err := ResponsesRequestStreams(body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true, nil
	}
	if stream {
		return h.serveAnthropicResponsesStreamAttempt(w, r, body, attempt, allowFallback)
	}

	if h.gateway != nil && attempt.Target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return h.serveGatewayBuffered(w, r, body, attempt, allowFallback, openaiAnthropicResponseCodes)
	}
	response, err := h.translator.OpenAIResponsesToAnthropic(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, openaiAnthropicResponseCodes, writeOpenAIError)
}
func (h *OpenAIHandler) serveAnthropicResponsesStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.OpenAIResponsesToAnthropicStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedStreamResponse(w, response, allowFallback, openaiAnthropicResponseCodes, writeOpenAIError)
}
func (h *OpenAIHandler) serveGeminiResponsesAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	stream, err := ResponsesRequestStreams(body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true, nil
	}
	if stream {
		return h.serveGeminiResponsesStreamAttempt(w, r, body, attempt, allowFallback)
	}
	return h.serveGeminiResponsesBufferedAttempt(w, r, body, attempt, allowFallback)
}
func (h *OpenAIHandler) serveGeminiResponsesStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	translator, ok := h.translator.(geminiResponsesStreamCrossProtocolTranslator)
	if !ok {
		return false, errors.New("Gemini Responses stream translator is not configured")
	}
	response, err := translator.OpenAIResponsesToGeminiStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedStreamResponse(w, response, allowFallback, openaiGeminiResponseCodes, writeOpenAIError)
}
func (h *OpenAIHandler) serveGeminiResponsesBufferedAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	if h.gateway != nil && attempt.Target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return h.serveGatewayBuffered(w, r, body, attempt, allowFallback, openaiGeminiResponseCodes)
	}
	translator, ok := h.translator.(geminiResponsesCrossProtocolTranslator)
	if !ok {
		return false, errors.New("Gemini Responses cross-protocol translator is not configured")
	}
	response, err := translator.OpenAIResponsesToGemini(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, openaiGeminiResponseCodes, writeOpenAIError)
}
