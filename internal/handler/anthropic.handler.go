package handler

// anthropic.handler.go groups the Anthropic entrypoint by endpoint name:
// ServeHTTP dispatch (anthropic_handler.go), POST /v1/messages -> OpenAI upstream
// and -> Gemini upstream, plus Anthropic native proxy.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

// ---- from anthropic_handler.go ----
type AnthropicHandler struct {
	target     *provider.Target
	router     Router
	forwarder  Forwarder
	translator AnthropicTranslator
}

func NewAnthropicRoutedHandler(router Router, target *provider.Target, forwarder Forwarder, translator AnthropicTranslator) *AnthropicHandler {
	return &AnthropicHandler{target: target, router: router, forwarder: forwarder, translator: translator}
}

func (h *AnthropicHandler) Ready() bool { return h.target != nil || h.router != nil }

func (h *AnthropicHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.router == nil {
		h.serveLegacy(w, r)
		return
	}
	model := anthropicRequestModel(r)
	plan, err := h.router.Resolve(r.Context(), Request{Protocol: provider.ProtocolAnthropic, Operation: r.URL.Path, Model: model})
	if err != nil {
		status := http.StatusBadGateway
		message := err.Error()
		if errors.Is(err, ErrNoRoute) {
			status = http.StatusServiceUnavailable
			message = "no Anthropic route configured"
		}
		writeAnthropicError(w, status, "api_error", message)
		return
	}
	if len(plan.Attempts) == 0 {
		writeAnthropicError(w, http.StatusServiceUnavailable, "api_error", "no Anthropic route configured")
		return
	}
	if len(plan.Attempts) == 1 && plan.Attempts[0].Target.EffectiveProtocol() == provider.ProtocolAnthropic && plan.Attempts[0].Model == model {
		if err := h.forwarder.ServeHTTPTo(w, r, plan.Attempts[0].Target, false); err != nil {
			writeAnthropicError(w, http.StatusBadGateway, "api_error", err.Error())
		}
		return
	}
	body, err := ReplayBody(r)
	if err != nil {
		if errors.Is(err, ErrReplayBodyTooLarge) {
			writeAnthropicError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", err.Error())
			return
		}
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	var lastErr error
	for i, attempt := range plan.Attempts {
		allowFallback := i < len(plan.Attempts)-1
		switch attempt.Target.EffectiveProtocol() {
		case provider.ProtocolAnthropic:
			attemptBody := body
			if attempt.Model != model {
				attemptBody, err = RewriteTopLevelModel(body, attempt.Model)
				if err != nil {
					writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
					return
				}
			}
			if err := h.forwarder.ServeHTTPTo(w, CloneWithBody(r, attemptBody), attempt.Target, allowFallback); err != nil {
				lastErr = err
				continue
			}
			return
		case provider.ProtocolOpenAI:
			done, attemptErr := h.serveOpenAIAttempt(w, r, body, attempt, allowFallback)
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
	writeAnthropicError(w, http.StatusBadGateway, "api_error", lastErr.Error())
}

func (h *AnthropicHandler) serveLegacy(w http.ResponseWriter, r *http.Request) {
	if h.target == nil {
		writeAnthropicError(w, http.StatusServiceUnavailable, "api_error", "no Anthropic upstream configured")
		return
	}
	if err := h.forwarder.ServeHTTPTo(w, r, *h.target, false); err != nil {
		writeAnthropicError(w, http.StatusBadGateway, "api_error", err.Error())
	}
}

func writeAnthropicError(w http.ResponseWriter, status int, errorType, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": errorType, "message": message}})
}

// AnthropicTranslator is the translator surface used by AnthropicHandler.
type AnthropicTranslator interface {
	anthropicCrossProtocolTranslator
	anthropicGeminiCrossProtocolTranslator
	anthropicGeminiStreamCrossProtocolTranslator
}

// ---- from anthropic_proxy.go ----
type AnthropicProxy struct {
	Proxy
}

func NewAnthropicProxyWithBearerTokenResolver(logger *slog.Logger, defaultVersion string, bearerTokens BearerTokenResolver) *AnthropicProxy {
	return &AnthropicProxy{Proxy: *NewProxy(Options{
		Logger:          logger,
		Label:           "Anthropic",
		StripHeaders:    []string{"Authorization", "X-Api-Key", "X-Kokekokkor-Provider"},
		DefaultHeaders:  map[string]string{"Anthropic-Version": defaultVersion},
		ApplyCredential: anthropicApplyCredential,
	}, bearerTokens)}
}

func anthropicApplyCredential(req *http.Request, bearerToken string, target provider.Target) {
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
		return
	}
	if target.APIKey != "" {
		req.Header.Set("X-Api-Key", target.APIKey)
	}
}

// ---- from anthropic_messages_openai.go ----
// anthropicOpenAITranslationCodes classifies translation failures for Anthropic
// clients; the same codes apply to every upstream protocol.
var anthropicOpenAITranslationCodes = ErrorCodes{
	Response:    "api_error",
	Request:     "invalid_request_error",
	Unsupported: "invalid_request_error",
}

var anthropicOpenAIResponseCodes = ErrorCodes{
	Upstream: "api_error",
	Label:    "OpenAI",
}

var anthropicGeminiResponseCodes = ErrorCodes{
	Upstream: "api_error",
	Label:    "Gemini",
}

type anthropicCrossProtocolTranslator interface {
	AnthropicMessagesToOpenAI(context.Context, provider.Target, string, http.Header, []byte) (UpstreamCallResponse, error)
	AnthropicMessagesToOpenAIStream(context.Context, provider.Target, string, http.Header, []byte) (UpstreamStreamResponse, error)
}

func (h *AnthropicHandler) serveOpenAIAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		err := CompatibilityError{
			Feature: "operation",
			Reason:  fmt.Sprintf("Anthropic operation %s %s has no OpenAI translation yet", r.Method, r.URL.Path),
		}
		if allowFallback {
			return false, err
		}
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return true, nil
	}
	if h.translator == nil {
		return false, errors.New("cross-protocol translator is not configured")
	}

	stream, err := MessagesRequestStreams(body)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return true, nil
	}
	if stream {
		return h.serveOpenAIStreamAttempt(w, r, body, attempt, allowFallback)
	}
	return h.serveOpenAIBufferedAttempt(w, r, body, attempt, allowFallback)
}

func (h *AnthropicHandler) serveOpenAIBufferedAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.AnthropicMessagesToOpenAI(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := anthropicHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, anthropicOpenAIResponseCodes, writeAnthropicError)
}

func (h *AnthropicHandler) serveOpenAIStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.AnthropicMessagesToOpenAIStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := anthropicHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedStreamResponse(w, response, allowFallback, anthropicOpenAIResponseCodes, writeAnthropicError)
}

func anthropicHandleCrossProtocolError(w http.ResponseWriter, err error, allowFallback bool) (bool, error) {
	return HandleTranslationError(w, err, allowFallback, anthropicOpenAITranslationCodes, writeAnthropicError)
}

// ---- from anthropic_messages_gemini.go ----
type anthropicGeminiCrossProtocolTranslator interface {
	AnthropicMessagesToGemini(context.Context, provider.Target, string, http.Header, []byte) (UpstreamCallResponse, error)
}

type anthropicGeminiStreamCrossProtocolTranslator interface {
	AnthropicMessagesToGeminiStream(context.Context, provider.Target, string, http.Header, []byte) (UpstreamStreamResponse, error)
}

func (h *AnthropicHandler) serveGeminiAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		err := CompatibilityError{Feature: "operation", Reason: fmt.Sprintf("Anthropic operation %s %s has no Gemini translation yet", r.Method, r.URL.Path)}
		if allowFallback {
			return false, err
		}
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return true, nil
	}
	stream, err := MessagesRequestStreams(body)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return true, nil
	}
	if stream {
		translator, ok := h.translator.(anthropicGeminiStreamCrossProtocolTranslator)
		if !ok {
			return false, errors.New("Gemini stream cross-protocol translator is not configured")
		}
		response, err := translator.AnthropicMessagesToGeminiStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
		if done, retryErr := anthropicHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
			return done, retryErr
		}
		return WriteTranslatedStreamResponse(w, response, allowFallback, anthropicGeminiResponseCodes, writeAnthropicError)
	}
	translator, ok := h.translator.(anthropicGeminiCrossProtocolTranslator)
	if !ok {
		return false, errors.New("Gemini cross-protocol translator is not configured")
	}
	response, err := translator.AnthropicMessagesToGemini(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := anthropicHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, anthropicGeminiResponseCodes, writeAnthropicError)
}
