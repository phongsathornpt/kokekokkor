package handler

// openai.handler.go groups the OpenAI entrypoint by endpoint name:
// ServeHTTP dispatch, POST /v1/chat/completions, POST /v1/responses,
// /v1/responses/* + /v1/conversations* stored state, per-upstream dispatch,
// plus OpenAI-compatible native proxy.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

// ---- from openai_handler.go ----
type OpenAIHandler struct {
	router             Router
	forwarder          Forwarder
	translator         OpenAITranslator
	realtimeTranslator RealtimeCrossProtocolTranslator
}

func NewOpenAIHandler(router Router, forwarder Forwarder, translators ...OpenAITranslator) *OpenAIHandler {
	handler := &OpenAIHandler{router: router, forwarder: forwarder}
	if len(translators) != 0 {
		handler.translator = translators[0]
	}
	return handler
}

func NewOpenAIHandlerWithRealtime(router Router, forwarder Forwarder, realtime RealtimeCrossProtocolTranslator, translators ...OpenAITranslator) *OpenAIHandler {
	handler := NewOpenAIHandler(router, forwarder, translators...)
	handler.realtimeTranslator = realtime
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

	model := openaiRequestModel(r)
	plan, err := h.router.Resolve(r.Context(), Request{
		Protocol:  provider.ProtocolOpenAI,
		Operation: r.URL.Path,
		Model:     model,
	})
	if err != nil {
		status := http.StatusBadGateway
		code := "routing_error"
		if errors.Is(err, ErrNoRoute) {
			status = http.StatusServiceUnavailable
			code = "no_route"
		}
		writeOpenAIError(w, status, code, err.Error())
		return
	}
	if len(plan.Attempts) == 0 {
		writeOpenAIError(w, http.StatusServiceUnavailable, "no_route", ErrNoRoute.Error())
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

	var lastErr error
	for i, attempt := range plan.Attempts {
		allowFallback := i < len(plan.Attempts)-1

		switch attempt.Target.EffectiveProtocol() {
		case provider.ProtocolOpenAI:
			attemptBody := body
			if attempt.Model != model {
				attemptBody, err = RewriteTopLevelModel(body, attempt.Model)
				if err != nil {
					writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
					return
				}
			}
			attemptRequest := CloneWithBody(r, attemptBody)
			if err := h.forwarder.ServeHTTPTo(w, attemptRequest, attempt.Target, allowFallback); err != nil {
				lastErr = err
				continue
			}
			return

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

// ---- from openaicompat_proxy.go ----
type OpenAICompatProxy struct {
	Proxy
}

func NewOpenAICompatProxyWithBearerTokenResolver(logger *slog.Logger, bearerTokens BearerTokenResolver) *OpenAICompatProxy {
	return &OpenAICompatProxy{Proxy: *NewProxy(Options{
		Logger:          logger,
		Label:           "OpenAI-compatible",
		StripHeaders:    []string{"Authorization", "X-Kokekokkor-Provider"},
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

// ---- from openai_dispatch_anthropic.go ----
// openaiOpenAITranslationCodes classifies translation failures for OpenAI clients;
// the same codes apply to every upstream protocol.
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
	OpenAIChatToAnthropic(context.Context, provider.Target, string, http.Header, []byte) (UpstreamCallResponse, error)
	OpenAIChatToAnthropicStream(context.Context, provider.Target, string, http.Header, []byte) (UpstreamStreamResponse, error)
	OpenAIResponsesToAnthropic(context.Context, provider.Target, string, http.Header, []byte) (UpstreamCallResponse, error)
	OpenAIResponsesToAnthropicStream(context.Context, provider.Target, string, http.Header, []byte) (UpstreamStreamResponse, error)
}

func (h *OpenAIHandler) serveAnthropicAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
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
	err := CompatibilityError{
		Feature: "operation",
		Reason:  fmt.Sprintf("OpenAI operation %s %s has no Anthropic translation yet", r.Method, r.URL.Path),
	}
	if allowFallback {
		return false, err
	}
	writeOpenAIError(w, http.StatusBadRequest, "unsupported_feature", err.Error())
	return true, nil
}

func openaiHandleCrossProtocolError(w http.ResponseWriter, err error, allowFallback bool) (bool, error) {
	return HandleTranslationError(w, err, allowFallback, openaiOpenAITranslationCodes, writeOpenAIError)
}

// ---- from openai_dispatch_gemini.go ----
type geminiChatCrossProtocolTranslator interface {
	OpenAIChatToGemini(context.Context, provider.Target, string, http.Header, []byte) (UpstreamCallResponse, error)
}

type geminiChatStreamCrossProtocolTranslator interface {
	OpenAIChatToGeminiStream(context.Context, provider.Target, string, http.Header, []byte) (UpstreamStreamResponse, error)
}

type geminiResponsesCrossProtocolTranslator interface {
	OpenAIResponsesToGemini(context.Context, provider.Target, string, http.Header, []byte) (UpstreamCallResponse, error)
}

type geminiResponsesStreamCrossProtocolTranslator interface {
	OpenAIResponsesToGeminiStream(context.Context, provider.Target, string, http.Header, []byte) (UpstreamStreamResponse, error)
}

func (h *OpenAIHandler) serveGeminiAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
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
	err := CompatibilityError{
		Feature: "operation",
		Reason:  fmt.Sprintf("OpenAI operation %s %s has no Gemini translation yet", r.Method, r.URL.Path),
	}
	if allowFallback {
		return false, err
	}
	writeOpenAIError(w, http.StatusBadRequest, "unsupported_feature", err.Error())
	return true, nil
}

// ---- from openai_chat_completions.go ----
// Endpoint handler for POST /v1/chat/completions: cross-protocol attempts
// to Anthropic and Gemini upstreams, buffered and streaming.
func (h *OpenAIHandler) serveAnthropicChatAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
	stream, err := ChatRequestStreams(body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true, nil
	}
	if stream {
		return h.serveAnthropicChatStreamAttempt(w, r, body, attempt, allowFallback)
	}
	return h.serveAnthropicBufferedAttempt(w, r, body, attempt, allowFallback)
}
func (h *OpenAIHandler) serveAnthropicBufferedAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.OpenAIChatToAnthropic(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, openaiAnthropicResponseCodes, writeOpenAIError)
}
func (h *OpenAIHandler) serveAnthropicChatStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.OpenAIChatToAnthropicStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedStreamResponse(w, response, allowFallback, openaiAnthropicResponseCodes, writeOpenAIError)
}
func (h *OpenAIHandler) serveGeminiChatAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
	stream, err := ChatRequestStreams(body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true, nil
	}
	if stream {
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

// ---- from openai_responses.go ----
// Endpoint handler for POST /v1/responses: cross-protocol attempts to
// Anthropic and Gemini upstreams, buffered and streaming.
func (h *OpenAIHandler) serveAnthropicResponsesAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
	stream, err := ResponsesRequestStreams(body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true, nil
	}
	if stream {
		return h.serveAnthropicResponsesStreamAttempt(w, r, body, attempt, allowFallback)
	}

	response, err := h.translator.OpenAIResponsesToAnthropic(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, openaiAnthropicResponseCodes, writeOpenAIError)
}
func (h *OpenAIHandler) serveAnthropicResponsesStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.OpenAIResponsesToAnthropicStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedStreamResponse(w, response, allowFallback, openaiAnthropicResponseCodes, writeOpenAIError)
}
func (h *OpenAIHandler) serveGeminiResponsesAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
	stream, err := ResponsesRequestStreams(body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true, nil
	}
	if stream {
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

// ---- from openai_stored_state.go ----
// Endpoint handlers for gateway-hosted OpenAI state: stored responses
// (/v1/responses/*) and conversations (/v1/conversations*). Same-protocol
// upstream passthrough never reaches these helpers.
func (h *OpenAIHandler) serveStoredResponse(w http.ResponseWriter, r *http.Request) bool {
	manager, ok := h.translator.(StoredResponseManager)
	if !ok {
		return false
	}
	status, payload, handled, err := manager.HandleStoredResponse(r.Context(), r.Method, r.URL.Path)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true
	}
	if !handled {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(payload)
	return true
}

func (h *OpenAIHandler) serveConversation(w http.ResponseWriter, r *http.Request) bool {
	manager, ok := h.translator.(ConversationManager)
	if !ok {
		return false
	}
	body, err := ReplayBody(r)
	if err != nil {
		if errors.Is(err, ErrReplayBodyTooLarge) {
			writeOpenAIError(w, http.StatusRequestEntityTooLarge, "request_too_large", err.Error())
			return true
		}
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true
	}
	status, payload, handled, err := manager.HandleConversation(r.Context(), r.Method, r.URL.Path, body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true
	}
	if !handled {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(payload)
	return true
}
