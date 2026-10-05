package anthropic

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

// openAITranslationCodes classifies translation failures for Anthropic
// clients; the same codes apply to every upstream protocol.
var openAITranslationCodes = forward.ErrorCodes{
	Response:    "api_error",
	Request:     "invalid_request_error",
	Unsupported: "invalid_request_error",
}

var openAIResponseCodes = forward.ErrorCodes{
	Upstream: "api_error",
	Label:    "OpenAI",
}

var geminiResponseCodes = forward.ErrorCodes{
	Upstream: "api_error",
	Label:    "Gemini",
}

type CrossProtocolTranslator interface {
	AnthropicMessagesToOpenAI(context.Context, provider.Target, string, http.Header, []byte) (upstream.Response, error)
	AnthropicMessagesToOpenAIStream(context.Context, provider.Target, string, http.Header, []byte) (upstream.StreamResponse, error)
}

func (h *Handler) serveOpenAIAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt routing.Attempt, allowFallback bool) (bool, error) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		err := apptranslation.CompatibilityError{
			Feature: "operation",
			Reason:  fmt.Sprintf("Anthropic operation %s %s has no OpenAI translation yet", r.Method, r.URL.Path),
		}
		if allowFallback {
			return false, err
		}
		writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return true, nil
	}
	if h.translator == nil {
		return false, errors.New("cross-protocol translator is not configured")
	}

	stream, err := MessagesRequestStreams(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return true, nil
	}
	if stream {
		return h.serveOpenAIStreamAttempt(w, r, body, attempt, allowFallback)
	}
	return h.serveOpenAIBufferedAttempt(w, r, body, attempt, allowFallback)
}

func (h *Handler) serveOpenAIBufferedAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt routing.Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.AnthropicMessagesToOpenAI(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := handleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return forward.WriteTranslatedResponse(w, response, allowFallback, openAIResponseCodes, writeError)
}

func (h *Handler) serveOpenAIStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt routing.Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.AnthropicMessagesToOpenAIStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := handleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return forward.WriteTranslatedStreamResponse(w, response, allowFallback, openAIResponseCodes, writeError)
}

func handleCrossProtocolError(w http.ResponseWriter, err error, allowFallback bool) (bool, error) {
	return forward.HandleTranslationError(w, err, allowFallback, openAITranslationCodes, writeError)
}
