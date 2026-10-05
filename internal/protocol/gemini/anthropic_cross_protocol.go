package gemini

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/application/routing"
	apptranslation "github.com/phongsathornpt/kokekokkor/internal/application/translation"
	"github.com/phongsathornpt/kokekokkor/internal/application/upstream"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/protocol/internal/forward"
)

type anthropicCrossProtocolTranslator interface {
	GeminiGenerateContentToAnthropic(context.Context, provider.Target, string, http.Header, []byte) (upstream.Response, error)
}

type anthropicStreamCrossProtocolTranslator interface {
	GeminiStreamGenerateContentToAnthropic(context.Context, provider.Target, string, http.Header, []byte) (upstream.StreamResponse, error)
}

func (h *Handler) serveAnthropicAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt routing.Attempt, allowFallback bool) (bool, error) {
	if r.Method != http.MethodPost {
		return h.unsupportedAnthropicOperation(w, r, allowFallback)
	}
	if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
		translator, ok := h.translator.(anthropicStreamCrossProtocolTranslator)
		if !ok {
			return false, errors.New("Anthropic stream cross-protocol translator is not configured")
		}
		response, err := translator.GeminiStreamGenerateContentToAnthropic(r.Context(), attempt.Target, attempt.Model, r.Header, body)
		if done, retryErr := handleTranslationError(w, err, allowFallback); done || retryErr != nil {
			return done, retryErr
		}
		return forward.WriteTranslatedStreamResponse(w, response, allowFallback, anthropicResponseCodes, writeError)
	}
	if !strings.HasSuffix(r.URL.Path, ":generateContent") {
		return h.unsupportedAnthropicOperation(w, r, allowFallback)
	}
	translator, ok := h.translator.(anthropicCrossProtocolTranslator)
	if !ok {
		return false, errors.New("Anthropic cross-protocol translator is not configured")
	}
	response, err := translator.GeminiGenerateContentToAnthropic(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := handleTranslationError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return forward.WriteTranslatedResponse(w, response, allowFallback, anthropicResponseCodes, writeError)
}

func (h *Handler) unsupportedAnthropicOperation(w http.ResponseWriter, r *http.Request, allowFallback bool) (bool, error) {
	err := apptranslation.CompatibilityError{Feature: "operation", Reason: fmt.Sprintf("Gemini operation %s %s has no Anthropic translation yet", r.Method, r.URL.Path)}
	if allowFallback {
		return false, err
	}
	writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
	return true, nil
}
