package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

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
