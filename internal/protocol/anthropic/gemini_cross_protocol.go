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

type geminiCrossProtocolTranslator interface {
	AnthropicMessagesToGemini(context.Context, provider.Target, string, http.Header, []byte) (upstream.Response, error)
}

type geminiStreamCrossProtocolTranslator interface {
	AnthropicMessagesToGeminiStream(context.Context, provider.Target, string, http.Header, []byte) (upstream.StreamResponse, error)
}

func (h *Handler) serveGeminiAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt routing.Attempt, allowFallback bool) (bool, error) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		err := apptranslation.CompatibilityError{Feature: "operation", Reason: fmt.Sprintf("Anthropic operation %s %s has no Gemini translation yet", r.Method, r.URL.Path)}
		if allowFallback {
			return false, err
		}
		writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return true, nil
	}
	stream, err := MessagesRequestStreams(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return true, nil
	}
	if stream {
		translator, ok := h.translator.(geminiStreamCrossProtocolTranslator)
		if !ok {
			return false, errors.New("Gemini stream cross-protocol translator is not configured")
		}
		response, err := translator.AnthropicMessagesToGeminiStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
		if done, retryErr := handleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
			return done, retryErr
		}
		return forward.WriteTranslatedStreamResponse(w, response, allowFallback, geminiResponseCodes, writeError)
	}
	translator, ok := h.translator.(geminiCrossProtocolTranslator)
	if !ok {
		return false, errors.New("Gemini cross-protocol translator is not configured")
	}
	response, err := translator.AnthropicMessagesToGemini(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := handleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return forward.WriteTranslatedResponse(w, response, allowFallback, geminiResponseCodes, writeError)
}
