package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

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

func (h *OpenAIHandler) serveAnthropicResponsesStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.OpenAIResponsesToAnthropicStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedStreamResponse(w, response, allowFallback, openaiAnthropicResponseCodes, writeOpenAIError)
}

func openaiHandleCrossProtocolError(w http.ResponseWriter, err error, allowFallback bool) (bool, error) {
	return HandleTranslationError(w, err, allowFallback, openaiOpenAITranslationCodes, writeOpenAIError)
}
