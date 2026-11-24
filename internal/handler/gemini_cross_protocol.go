package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

// geminiOpenAITranslationCodes classifies translation failures for Gemini
// clients; the same codes apply to every upstream protocol.
var geminiOpenAITranslationCodes = ErrorCodes{
	Response:    "INTERNAL",
	Request:     "INVALID_ARGUMENT",
	Unsupported: "INVALID_ARGUMENT",
}

var geminiOpenAIResponseCodes = ErrorCodes{
	Upstream:        "UNAVAILABLE",
	Label:           "OpenAI",
	ForceSSEHeaders: true,
}

var geminiAnthropicResponseCodes = ErrorCodes{
	Upstream:        "UNAVAILABLE",
	Label:           "Anthropic",
	ForceSSEHeaders: true,
}

type geminiCrossProtocolTranslator interface {
	GeminiGenerateContentToOpenAI(context.Context, provider.Target, string, http.Header, []byte) (UpstreamCallResponse, error)
}

type streamgeminiCrossProtocolTranslator interface {
	GeminiStreamGenerateContentToOpenAI(context.Context, provider.Target, string, http.Header, []byte) (UpstreamStreamResponse, error)
}

func (h *GeminiHandler) serveOpenAIAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt Attempt, allowFallback bool) (bool, error) {
	if h.translator == nil {
		return false, errors.New("OpenAI cross-protocol translator is not configured")
	}
	if r.Method != http.MethodPost {
		return h.unsupportedOpenAIOperation(w, r, allowFallback)
	}
	if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
		translator, ok := h.translator.(streamgeminiCrossProtocolTranslator)
		if !ok {
			return false, errors.New("OpenAI stream cross-protocol translator is not configured")
		}
		response, err := translator.GeminiStreamGenerateContentToOpenAI(r.Context(), attempt.Target, attempt.Model, r.Header, body)
		if done, retryErr := handleTranslationError(w, err, allowFallback); done || retryErr != nil {
			return done, retryErr
		}
		return WriteTranslatedStreamResponse(w, response, allowFallback, geminiOpenAIResponseCodes, writeGeminiError)
	}
	if !strings.HasSuffix(r.URL.Path, ":generateContent") {
		return h.unsupportedOpenAIOperation(w, r, allowFallback)
	}

	response, err := h.translator.GeminiGenerateContentToOpenAI(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := handleTranslationError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, geminiOpenAIResponseCodes, writeGeminiError)
}

func (h *GeminiHandler) unsupportedOpenAIOperation(w http.ResponseWriter, r *http.Request, allowFallback bool) (bool, error) {
	err := CompatibilityError{
		Feature: "operation",
		Reason:  fmt.Sprintf("Gemini operation %s %s has no OpenAI translation yet", r.Method, r.URL.Path),
	}
	if allowFallback {
		return false, err
	}
	writeGeminiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
	return true, nil
}

func handleTranslationError(w http.ResponseWriter, err error, allowFallback bool) (bool, error) {
	return HandleTranslationError(w, err, allowFallback, geminiOpenAITranslationCodes, writeGeminiError)
}
