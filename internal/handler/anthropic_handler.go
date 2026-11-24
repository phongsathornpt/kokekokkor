package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

type AnthropicHandler struct {
	target     *provider.Target
	router     Router
	forwarder  Forwarder
	translator AnthropicTranslator
}

func NewAnthropicRoutedHandler(router Router, target *provider.Target, forwarder Forwarder, translator AnthropicTranslator) *AnthropicHandler {
	return &AnthropicHandler{target: target, router: router, forwarder: forwarder, translator: translator}
}

func (h *AnthropicHandler) Ready() bool { return h.target != nil || h.router != nil }

func (h *AnthropicHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.router == nil {
		h.serveLegacy(w, r)
		return
	}
	model := anthropicRequestModel(r)
	plan, err := h.router.Resolve(r.Context(), Request{Protocol: provider.ProtocolAnthropic, Operation: r.URL.Path, Model: model})
	if err != nil {
		status := http.StatusBadGateway
		message := err.Error()
		if errors.Is(err, ErrNoRoute) {
			status = http.StatusServiceUnavailable
			message = "no Anthropic route configured"
		}
		writeAnthropicError(w, status, "api_error", message)
		return
	}
	if len(plan.Attempts) == 0 {
		writeAnthropicError(w, http.StatusServiceUnavailable, "api_error", "no Anthropic route configured")
		return
	}
	if len(plan.Attempts) == 1 && plan.Attempts[0].Target.EffectiveProtocol() == provider.ProtocolAnthropic && plan.Attempts[0].Model == model {
		if err := h.forwarder.ServeHTTPTo(w, r, plan.Attempts[0].Target, false); err != nil {
			writeAnthropicError(w, http.StatusBadGateway, "api_error", err.Error())
		}
		return
	}
	body, err := ReplayBody(r)
	if err != nil {
		if errors.Is(err, ErrReplayBodyTooLarge) {
			writeAnthropicError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", err.Error())
			return
		}
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	var lastErr error
	for i, attempt := range plan.Attempts {
		allowFallback := i < len(plan.Attempts)-1
		switch attempt.Target.EffectiveProtocol() {
		case provider.ProtocolAnthropic:
			attemptBody := body
			if attempt.Model != model {
				attemptBody, err = RewriteTopLevelModel(body, attempt.Model)
				if err != nil {
					writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
					return
				}
			}
			if err := h.forwarder.ServeHTTPTo(w, CloneWithBody(r, attemptBody), attempt.Target, allowFallback); err != nil {
				lastErr = err
				continue
			}
			return
		case provider.ProtocolOpenAI:
			done, attemptErr := h.serveOpenAIAttempt(w, r, body, attempt, allowFallback)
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
	writeAnthropicError(w, http.StatusBadGateway, "api_error", lastErr.Error())
}

func (h *AnthropicHandler) serveLegacy(w http.ResponseWriter, r *http.Request) {
	if h.target == nil {
		writeAnthropicError(w, http.StatusServiceUnavailable, "api_error", "no Anthropic upstream configured")
		return
	}
	if err := h.forwarder.ServeHTTPTo(w, r, *h.target, false); err != nil {
		writeAnthropicError(w, http.StatusBadGateway, "api_error", err.Error())
	}
}

func writeAnthropicError(w http.ResponseWriter, status int, errorType, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": errorType, "message": message}})
}

// AnthropicTranslator is the translator surface used by AnthropicHandler.
type AnthropicTranslator interface {
	anthropicCrossProtocolTranslator
	anthropicGeminiCrossProtocolTranslator
	anthropicGeminiStreamCrossProtocolTranslator
}
