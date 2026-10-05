package openai

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/application/routing"
	apptranslation "github.com/phongsathornpt/kokekokkor/internal/application/translation"
	"github.com/phongsathornpt/kokekokkor/internal/application/upstream"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/protocol/internal/forward"
)

// openAITranslationCodes classifies translation failures for OpenAI clients;
// the same codes apply to every upstream protocol.
var openAITranslationCodes = forward.ErrorCodes{
	Response:    "translation_error",
	Request:     "invalid_request",
	Unsupported: "unsupported_feature",
}

var anthropicResponseCodes = forward.ErrorCodes{
	Upstream: "upstream_error",
	Label:    "Anthropic",
}

var geminiResponseCodes = forward.ErrorCodes{
	Upstream: "upstream_error",
	Label:    "Gemini",
}

type ConversationManager interface {
	HandleConversation(context.Context, string, string, []byte) (int, []byte, bool, error)
}

type StoredResponseManager interface {
	HandleStoredResponse(context.Context, string, string) (int, []byte, bool, error)
}

type CrossProtocolTranslator interface {
	OpenAIChatToAnthropic(context.Context, provider.Target, string, http.Header, []byte) (upstream.Response, error)
	OpenAIChatToAnthropicStream(context.Context, provider.Target, string, http.Header, []byte) (upstream.StreamResponse, error)
	OpenAIResponsesToAnthropic(context.Context, provider.Target, string, http.Header, []byte) (upstream.Response, error)
	OpenAIResponsesToAnthropicStream(context.Context, provider.Target, string, http.Header, []byte) (upstream.StreamResponse, error)
}

func (h *Handler) serveAnthropicAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt routing.Attempt, allowFallback bool) (bool, error) {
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

func (h *Handler) serveAnthropicChatAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt routing.Attempt, allowFallback bool) (bool, error) {
	stream, err := ChatRequestStreams(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true, nil
	}
	if stream {
		return h.serveAnthropicChatStreamAttempt(w, r, body, attempt, allowFallback)
	}
	return h.serveAnthropicBufferedAttempt(w, r, body, attempt, allowFallback)
}

func (h *Handler) serveAnthropicResponsesAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt routing.Attempt, allowFallback bool) (bool, error) {
	stream, err := ResponsesRequestStreams(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true, nil
	}
	if stream {
		return h.serveAnthropicResponsesStreamAttempt(w, r, body, attempt, allowFallback)
	}

	response, err := h.translator.OpenAIResponsesToAnthropic(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := handleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return forward.WriteTranslatedResponse(w, response, allowFallback, anthropicResponseCodes, writeError)
}

func (h *Handler) unsupportedAnthropicOperation(w http.ResponseWriter, r *http.Request, allowFallback bool) (bool, error) {
	err := apptranslation.CompatibilityError{
		Feature: "operation",
		Reason:  fmt.Sprintf("OpenAI operation %s %s has no Anthropic translation yet", r.Method, r.URL.Path),
	}
	if allowFallback {
		return false, err
	}
	writeError(w, http.StatusBadRequest, "unsupported_feature", err.Error())
	return true, nil
}

func (h *Handler) serveAnthropicBufferedAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt routing.Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.OpenAIChatToAnthropic(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := handleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return forward.WriteTranslatedResponse(w, response, allowFallback, anthropicResponseCodes, writeError)
}

func (h *Handler) serveAnthropicChatStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt routing.Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.OpenAIChatToAnthropicStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := handleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return forward.WriteTranslatedStreamResponse(w, response, allowFallback, anthropicResponseCodes, writeError)
}

func (h *Handler) serveAnthropicResponsesStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt routing.Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.OpenAIResponsesToAnthropicStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := handleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return forward.WriteTranslatedStreamResponse(w, response, allowFallback, anthropicResponseCodes, writeError)
}

func handleCrossProtocolError(w http.ResponseWriter, err error, allowFallback bool) (bool, error) {
	return forward.HandleTranslationError(w, err, allowFallback, openAITranslationCodes, writeError)
}
