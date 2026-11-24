package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

type GeminiHandler struct {
	target     *provider.Target
	router     Router
	forwarder  Forwarder
	translator GeminiTranslator
}

func NewGeminiRoutedHandler(router Router, target *provider.Target, forwarder Forwarder, translators ...GeminiTranslator) *GeminiHandler {
	handler := &GeminiHandler{target: target, router: router, forwarder: forwarder}
	if len(translators) != 0 {
		handler.translator = translators[0]
	}
	return handler
}

func (h *GeminiHandler) Ready() bool { return h.target != nil || h.router != nil }

func (h *GeminiHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.router == nil {
		h.serveLegacy(w, r)
		return
	}
	model := geminiRequestModel(r.URL.Path)
	plan, err := h.router.Resolve(r.Context(), Request{Protocol: provider.ProtocolGemini, Operation: r.URL.Path, Model: model})
	if err != nil {
		status, googleStatus, message := http.StatusBadGateway, "UNAVAILABLE", err.Error()
		if errors.Is(err, ErrNoRoute) {
			status, message = http.StatusServiceUnavailable, "no Gemini route configured"
		}
		writeGeminiError(w, status, googleStatus, message)
		return
	}
	if len(plan.Attempts) == 0 {
		writeGeminiError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "no Gemini route configured")
		return
	}
	if len(plan.Attempts) == 1 && plan.Attempts[0].Target.EffectiveProtocol() == provider.ProtocolGemini && plan.Attempts[0].Model == model {
		if err := h.forwarder.ServeHTTPTo(w, r, plan.Attempts[0].Target, false); err != nil {
			writeGeminiError(w, http.StatusBadGateway, "UNAVAILABLE", err.Error())
		}
		return
	}
	body, err := ReplayBody(r)
	if err != nil {
		if errors.Is(err, ErrReplayBodyTooLarge) {
			writeGeminiError(w, http.StatusRequestEntityTooLarge, "RESOURCE_EXHAUSTED", err.Error())
			return
		}
		writeGeminiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		return
	}
	var lastErr error
	for i, attempt := range plan.Attempts {
		allowFallback := i < len(plan.Attempts)-1
		switch attempt.Target.EffectiveProtocol() {
		case provider.ProtocolGemini:
			attemptRequest := CloneWithBody(r, body)
			if attempt.Model != model {
				path, rewriteErr := rewriteModelPath(r.URL.Path, attempt.Model)
				if rewriteErr != nil {
					writeGeminiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", rewriteErr.Error())
					return
				}
				attemptRequest.URL.Path, attemptRequest.URL.RawPath = path, ""
			}
			if err := h.forwarder.ServeHTTPTo(w, attemptRequest, attempt.Target, allowFallback); err != nil {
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
		case provider.ProtocolAnthropic:
			done, attemptErr := h.serveAnthropicAttempt(w, r, body, attempt, allowFallback)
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
	writeGeminiError(w, http.StatusBadGateway, "UNAVAILABLE", lastErr.Error())
}

func (h *GeminiHandler) serveLegacy(w http.ResponseWriter, r *http.Request) {
	if h.target == nil {
		writeGeminiError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "no Gemini upstream configured")
		return
	}
	if err := h.forwarder.ServeHTTPTo(w, r, *h.target, false); err != nil {
		writeGeminiError(w, http.StatusBadGateway, "UNAVAILABLE", err.Error())
	}
}

func geminiRequestModel(path string) string {
	_, model, _, ok := splitModelPath(path)
	if !ok {
		return ""
	}
	return model
}

func rewriteModelPath(path, model string) (string, error) {
	if strings.TrimSpace(model) == "" {
		return "", errors.New("upstream Gemini model must not be empty")
	}
	prefix, existing, suffix, ok := splitModelPath(path)
	if !ok {
		return "", errors.New("Gemini model alias requires a models/{model} endpoint")
	}
	if existing == "" {
		return "", errors.New("Gemini request path does not contain a model")
	}
	return prefix + model + suffix, nil
}

// splitModelPath splits a Gemini endpoint path at the
// "/models/" marker, returning the prefix, the model, and the
// suffix that follows the model up to the next ":" or "/" separator.
func splitModelPath(path string) (prefix, model, suffix string, ok bool) {
	const marker = "/models/"
	index := strings.Index(path, marker)
	if index < 0 {
		return "", "", "", false
	}
	start := index + len(marker)
	rest := path[start:]
	end := len(rest)
	if separator := strings.IndexAny(rest, ":/"); separator >= 0 {
		end = separator
	}
	return path[:start], rest[:end], rest[end:], true
}

func writeGeminiError(w http.ResponseWriter, status int, googleStatus, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": status, "message": message, "status": googleStatus}})
}

// GeminiTranslator is the translator surface used by GeminiHandler.
type GeminiTranslator interface {
	geminiCrossProtocolTranslator
	streamgeminiCrossProtocolTranslator
	geminiAnthropicCrossProtocolTranslator
	geminiAnthropicStreamCrossProtocolTranslator
}
