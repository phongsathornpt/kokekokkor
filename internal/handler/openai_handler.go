package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

type OpenAIHandler struct {
	router             Router
	forwarder          Forwarder
	translator         OpenAITranslator
	realtimeTranslator RealtimeCrossProtocolTranslator
}

func NewOpenAIHandler(router Router, forwarder Forwarder, translators ...OpenAITranslator) *OpenAIHandler {
	handler := &OpenAIHandler{router: router, forwarder: forwarder}
	if len(translators) != 0 {
		handler.translator = translators[0]
	}
	return handler
}

func NewOpenAIHandlerWithRealtime(router Router, forwarder Forwarder, realtime RealtimeCrossProtocolTranslator, translators ...OpenAITranslator) *OpenAIHandler {
	handler := NewOpenAIHandler(router, forwarder, translators...)
	handler.realtimeTranslator = realtime
	return handler
}

func (h *OpenAIHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/v1/responses/") {
		if manager, ok := h.translator.(StoredResponseManager); ok {
			status, payload, handled, err := manager.HandleStoredResponse(r.Context(), r.Method, r.URL.Path)
			if err != nil {
				writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
				return
			}
			if handled {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write(payload)
				return
			}
		}
	}

	if strings.HasPrefix(r.URL.Path, "/v1/conversations") {
		if manager, ok := h.translator.(ConversationManager); ok {
			body, err := ReplayBody(r)
			if err != nil {
				writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
				return
			}
			status, payload, handled, err := manager.HandleConversation(r.Context(), r.Method, r.URL.Path, body)
			if err != nil {
				writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
				return
			}
			if handled {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write(payload)
				return
			}
		}
	}

	model := openaiRequestModel(r)
	plan, err := h.router.Resolve(r.Context(), Request{
		Protocol:  provider.ProtocolOpenAI,
		Operation: r.URL.Path,
		Model:     model,
	})
	if err != nil {
		status := http.StatusBadGateway
		code := "routing_error"
		if errors.Is(err, ErrNoRoute) {
			status = http.StatusServiceUnavailable
			code = "no_route"
		}
		writeOpenAIError(w, status, code, err.Error())
		return
	}
	if len(plan.Attempts) == 0 {
		writeOpenAIError(w, http.StatusServiceUnavailable, "no_route", ErrNoRoute.Error())
		return
	}

	if isRealtimeWebSocketRequest(r) {
		h.serveRealtimeWebSocket(w, r, plan, model)
		return
	}

	// Preserve the transparent fast path: one OpenAI-compatible target and no
	// alias means no full-body buffering or JSON re-encoding.
	if len(plan.Attempts) == 1 &&
		plan.Attempts[0].Target.EffectiveProtocol() == provider.ProtocolOpenAI &&
		plan.Attempts[0].Model == model {
		if err := h.forwarder.ServeHTTPTo(w, r, plan.Attempts[0].Target, false); err != nil {
			writeOpenAIError(w, http.StatusBadGateway, "upstream_error", err.Error())
		}
		return
	}

	body, err := ReplayBody(r)
	if err != nil {
		if errors.Is(err, ErrReplayBodyTooLarge) {
			writeOpenAIError(w, http.StatusRequestEntityTooLarge, "request_too_large", err.Error())
			return
		}
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	var lastErr error
	for i, attempt := range plan.Attempts {
		allowFallback := i < len(plan.Attempts)-1

		switch attempt.Target.EffectiveProtocol() {
		case provider.ProtocolOpenAI:
			attemptBody := body
			if attempt.Model != model {
				attemptBody, err = RewriteTopLevelModel(body, attempt.Model)
				if err != nil {
					writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
					return
				}
			}
			attemptRequest := CloneWithBody(r, attemptBody)
			if err := h.forwarder.ServeHTTPTo(w, attemptRequest, attempt.Target, allowFallback); err != nil {
				lastErr = err
				continue
			}
			return

		case provider.ProtocolAnthropic:
			done, attemptErr := h.serveAnthropicAttempt(w, r, body, attempt, allowFallback)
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
	writeOpenAIError(w, http.StatusBadGateway, "upstream_error", lastErr.Error())
}

func writeOpenAIError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    code,
			"code":    code,
		},
	})
}

// OpenAITranslator is the translator surface used by OpenAIHandler.
type OpenAITranslator interface {
	openaiCrossProtocolTranslator
	geminiChatCrossProtocolTranslator
	geminiChatStreamCrossProtocolTranslator
	geminiResponsesCrossProtocolTranslator
	geminiResponsesStreamCrossProtocolTranslator
	StoredResponseManager
	ConversationManager
}
