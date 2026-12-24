package handler

// gemini.dispatch.handler.go — Gemini entrypoint and per-upstream dispatch:
// ServeHTTP, path/model rewriting, the route-plan attempt loop, the native
// fast-path attempt, and the cross-protocol attempt helpers.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

// The Gemini dispatch surface: ServeHTTP routing, path/model rewriting, the
// route-plan attempt loop, the native fast path, and the per-upstream attempt
// helpers that pick and drive a translator for a cross-protocol target. Codecs
// live in the sibling gemini.codec / gemini.live files.
type GeminiHandler struct {
	target     *provider.Target
	router     provider.Router
	forwarder  Forwarder
	translator GeminiTranslator
	gateway    GatewayExecutor
}

// WithGateway attaches a gateway executor (validate -> usecase -> respond).
func (h *GeminiHandler) WithGateway(gateway GatewayExecutor) *GeminiHandler {
	h.gateway = gateway
	return h
}
func NewGeminiRoutedHandler(router provider.Router, target *provider.Target, forwarder Forwarder, translators ...GeminiTranslator) *GeminiHandler {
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
	plan, hasPlan := cachedRoutePlan(r.Context(), provider.ProtocolGemini, model)
	var err error
	if !hasPlan {
		plan, err = h.router.Resolve(r.Context(), provider.Request{Protocol: provider.ProtocolGemini, Model: model})
	}
	if err != nil {
		status, googleStatus, message := http.StatusBadGateway, "UNAVAILABLE", err.Error()
		if errors.Is(err, provider.ErrNoRoute) {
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
	h.serveUpstreamAttempts(w, r, plan, model, body)
}

// serveUpstreamAttempts iterates the route plan and forwards each attempt.
// Native Gemini targets keep the transparent fast path; cross-protocol
// attempts delegate to per-upstream handlers. Returning means the response
// was committed exactly once; falling through means try the next attempt.
func (h *GeminiHandler) serveUpstreamAttempts(w http.ResponseWriter, r *http.Request, plan provider.Plan, model string, body []byte) {
	var lastErr error
	for i, attempt := range plan.Attempts {
		allowFallback := i < len(plan.Attempts)-1
		switch attempt.Target.EffectiveProtocol() {
		case provider.ProtocolGemini:
			done, attemptErr := h.serveNativeAttempt(w, r, attempt, body, model, allowFallback)
			if done {
				return
			}
			if attemptErr != nil {
				lastErr = attemptErr
				continue
			}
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

// serveNativeAttempt forwards to a same-protocol Gemini upstream, rewriting
// only the models/{model} path segment. It reports done=true when the
// response was committed (including invalid-argument errors). A non-nil error
// is always a pre-commit failure: ServeHTTPTo returns nil once committed.
func (h *GeminiHandler) serveNativeAttempt(w http.ResponseWriter, r *http.Request, attempt provider.Attempt, body []byte, model string, allowFallback bool) (bool, error) {
	attemptRequest := CloneWithBody(r, body)
	if attempt.Model != model {
		path, err := rewriteModelPath(r.URL.Path, attempt.Model)
		if err != nil {
			writeGeminiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
			return true, nil
		}
		attemptRequest.URL.Path, attemptRequest.URL.RawPath = path, ""
	}
	if err := h.forwarder.ServeHTTPTo(w, attemptRequest, attempt.Target, allowFallback); err != nil {
		return false, err
	}
	return true, nil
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
type GeminiProxy struct {
	Proxy
}

func NewGeminiProxyWithBearerTokenResolver(logger *slog.Logger, bearerTokens BearerTokenResolver) *GeminiProxy {
	return &GeminiProxy{Proxy: *NewProxy(Options{
		Logger:          logger,
		Label:           "Gemini",
		StripHeaders:    []string{"Authorization", "X-Goog-Api-Key"},
		StripQueryKeys:  []string{"key"},
		ApplyCredential: geminiApplyCredential,
	}, bearerTokens)}
}
func geminiApplyCredential(req *http.Request, bearerToken string, target provider.Target) {
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
		return
	}
	if target.APIKey != "" {
		req.Header.Set("X-Goog-Api-Key", target.APIKey)
	}
}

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
	GeminiGenerateContentToOpenAI(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamCallResponse, error)
}
type streamgeminiCrossProtocolTranslator interface {
	GeminiStreamGenerateContentToOpenAI(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamStreamResponse, error)
}

func (h *GeminiHandler) serveOpenAIAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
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

	if h.gateway != nil && attempt.Target.EffectiveProtocol() != provider.ProtocolGemini {
		return h.serveGatewayBuffered(w, r, body, attempt, allowFallback, geminiOpenAIResponseCodes)
	}
	response, err := h.translator.GeminiGenerateContentToOpenAI(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := handleTranslationError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, geminiOpenAIResponseCodes, writeGeminiError)
}
func (h *GeminiHandler) unsupportedOpenAIOperation(w http.ResponseWriter, r *http.Request, allowFallback bool) (bool, error) {
	err := llm.CompatibilityError{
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

// serveGatewayBuffered validates the buffered cross-protocol attempt, sends a
// transport-neutral call to the gateway usecase, then writes the usecase
// result as the HTTP response (validate -> usecase -> respond).
func (h *GeminiHandler) serveGatewayBuffered(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool, codes ErrorCodes) (bool, error) {
	return serveGatewayBuffered(w, r, body, attempt, allowFallback, codes, provider.ProtocolGemini, h.gateway, handleTranslationError, writeGeminiError)
}

type geminiAnthropicCrossProtocolTranslator interface {
	GeminiGenerateContentToAnthropic(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamCallResponse, error)
}
type geminiAnthropicStreamCrossProtocolTranslator interface {
	GeminiStreamGenerateContentToAnthropic(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamStreamResponse, error)
}

func (h *GeminiHandler) serveAnthropicAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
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
	if h.gateway != nil && attempt.Target.EffectiveProtocol() != provider.ProtocolGemini {
		return h.serveGatewayBuffered(w, r, body, attempt, allowFallback, geminiAnthropicResponseCodes)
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
	err := llm.CompatibilityError{Feature: "operation", Reason: fmt.Sprintf("Gemini operation %s %s has no Anthropic translation yet", r.Method, r.URL.Path)}
	if allowFallback {
		return false, err
	}
	writeGeminiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
	return true, nil
}
