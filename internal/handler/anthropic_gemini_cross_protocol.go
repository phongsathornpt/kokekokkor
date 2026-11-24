package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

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
