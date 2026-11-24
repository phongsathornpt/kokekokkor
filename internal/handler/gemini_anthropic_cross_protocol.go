package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

type geminiAnthropicCrossProtocolTranslator interface {
	GeminiGenerateContentToAnthropic(context.Context, provider.Target, string, http.Header, []byte) (UpstreamCallResponse, error)
}

type geminiAnthropicStreamCrossProtocolTranslator interface {
	GeminiStreamGenerateContentToAnthropic(context.Context, provider.Target, string, http.Header, []byte) (UpstreamStreamResponse, error)
}

func (h *GeminiHandler) serveAnthropicAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
	if r.Method != http.MethodPost {
		return h.unsupportedAnthropicOperation(w, r, allowFallback)
	}
	if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
		translator, ok := h.translator.(geminiAnthropicStreamCrossProtocolTranslator)
		if !ok {
			return false, errors.New("Anthropic stream cross-protocol translator is not configured")
		}
		response, err := translator.GeminiStreamGenerateContentToAnthropic(r.Context(), attempt.Target, attempt.Model, r.Header, body)
		if done, retryErr := handleTranslationError(w, err, allowFallback); done || retryErr != nil {
			return done, retryErr
		}
		return WriteTranslatedStreamResponse(w, response, allowFallback, geminiAnthropicResponseCodes, writeGeminiError)
	}
	if !strings.HasSuffix(r.URL.Path, ":generateContent") {
		return h.unsupportedAnthropicOperation(w, r, allowFallback)
	}
	translator, ok := h.translator.(geminiAnthropicCrossProtocolTranslator)
	if !ok {
		return false, errors.New("Anthropic cross-protocol translator is not configured")
	}
	response, err := translator.GeminiGenerateContentToAnthropic(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := handleTranslationError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, geminiAnthropicResponseCodes, writeGeminiError)
}

func (h *GeminiHandler) unsupportedAnthropicOperation(w http.ResponseWriter, r *http.Request, allowFallback bool) (bool, error) {
	err := CompatibilityError{Feature: "operation", Reason: fmt.Sprintf("Gemini operation %s %s has no Anthropic translation yet", r.Method, r.URL.Path)}
	if allowFallback {
		return false, err
	}
	writeGeminiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
	return true, nil
}
