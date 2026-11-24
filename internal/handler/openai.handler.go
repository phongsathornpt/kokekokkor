package handler

// openai.handler.go — OpenAI surface by endpoint: entrypoint dispatch, chat/completions, responses, stored state, realtime, codecs, compat proxy.
import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

// openai.handler.go groups the OpenAI entrypoint by endpoint name:
// ServeHTTP dispatch, POST /v1/chat/completions, POST /v1/responses,
// /v1/responses/* + /v1/conversations* stored state, per-upstream dispatch,
// plus OpenAI-compatible native proxy.
type OpenAIHandler struct {
	router             provider.Router
	forwarder          Forwarder
	translator         OpenAITranslator
	realtimeTranslator RealtimeCrossProtocolTranslator
	gateway            GatewayExecutor
}

// GatewayExecutor is the thin transport-neutral gateway boundary the handler
// validates against (validate -> usecase -> respond). Implemented by
// usecase.GatewayService via handler adapters; optional for legacy tests.
// The handler owns route resolution + fallback iteration; the usecase owns
// the single-attempt translate -> upstream -> translate-back step.
type GatewayExecutor interface {
	ExecuteAttempt(context.Context, dto.GatewayAttempt) (dto.GatewayResult, error)
}

// WithGateway attaches a gateway executor (validate -> usecase -> respond).
// When absent, handlers keep the legacy direct-translator path.
func (h *OpenAIHandler) WithGateway(gateway GatewayExecutor) *OpenAIHandler {
	h.gateway = gateway
	return h
}

func NewOpenAIHandler(router provider.Router, forwarder Forwarder, realtime RealtimeCrossProtocolTranslator, translators ...OpenAITranslator) *OpenAIHandler {
	handler := &OpenAIHandler{router: router, forwarder: forwarder, realtimeTranslator: realtime}
	if len(translators) != 0 {
		handler.translator = translators[0]
	}
	return handler
}

func (h *OpenAIHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/v1/responses/") {
		if h.serveStoredResponse(w, r) {
			return
		}
	}

	if strings.HasPrefix(r.URL.Path, "/v1/conversations") {
		if h.serveConversation(w, r) {
			return
		}
	}

	model := openaiRequestModel(r)
	plan, err := h.router.Resolve(r.Context(), provider.Request{
		Protocol:  provider.ProtocolOpenAI,
		Operation: r.URL.Path,
		Model:     model,
	})
	if err != nil {
		status := http.StatusBadGateway
		code := "routing_error"
		if errors.Is(err, provider.ErrNoRoute) {
			status = http.StatusServiceUnavailable
			code = "no_route"
		}
		writeOpenAIError(w, status, code, err.Error())
		return
	}
	if len(plan.Attempts) == 0 {
		writeOpenAIError(w, http.StatusServiceUnavailable, "no_route", provider.ErrNoRoute.Error())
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

	h.serveUpstreamAttempts(w, r, plan, model, body)
}

// serveUpstreamAttempts iterates the route plan and forwards each attempt.
// Native OpenAI targets keep the transparent fast path; cross-protocol
// attempts delegate to per-upstream handlers. Returning means the response
// was committed exactly once; falling through means try the next attempt.
func (h *OpenAIHandler) serveUpstreamAttempts(w http.ResponseWriter, r *http.Request, plan provider.Plan, model string, body []byte) {
	var lastErr error
	for i, attempt := range plan.Attempts {
		allowFallback := i < len(plan.Attempts)-1

		switch attempt.Target.EffectiveProtocol() {
		case provider.ProtocolOpenAI:
			done, attemptErr := h.serveNativeAttempt(w, r, attempt, body, model, allowFallback)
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

// serveNativeAttempt forwards to a same-protocol OpenAI upstream, rewriting
// only the top-level model alias. It reports done=true when the response was
// committed (including invalid-request errors). A non-nil error is always a
// pre-commit failure: ServeHTTPTo returns nil once headers are committed.
func (h *OpenAIHandler) serveNativeAttempt(w http.ResponseWriter, r *http.Request, attempt provider.Attempt, body []byte, model string, allowFallback bool) (bool, error) {
	attemptBody := body
	if attempt.Model != model {
		rewritten, err := RewriteTopLevelModel(body, attempt.Model)
		if err != nil {
			writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return true, nil
		}
		attemptBody = rewritten
	}
	if err := h.forwarder.ServeHTTPTo(w, CloneWithBody(r, attemptBody), attempt.Target, allowFallback); err != nil {
		return false, err
	}
	return true, nil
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

type OpenAICompatProxy struct {
	Proxy
}

func NewOpenAICompatProxyWithBearerTokenResolver(logger *slog.Logger, bearerTokens BearerTokenResolver) *OpenAICompatProxy {
	return &OpenAICompatProxy{Proxy: *NewProxy(Options{
		Logger:          logger,
		Label:           "OpenAI-compatible",
		StripHeaders:    []string{"Authorization", "X-Kokekokkor-Provider"},
		ApplyCredential: openaicompatApplyCredential,
	}, bearerTokens)}
}

func openaicompatApplyCredential(req *http.Request, bearerToken string, target provider.Target) {
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
		return
	}
	if target.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+target.APIKey)
	}
}

// OpenAI error codes: translation failures share one classification for every
// upstream; per-upstream response codes tag the failing leg for fallback logs.
var openaiOpenAITranslationCodes = ErrorCodes{
	Response:    "translation_error",
	Request:     "invalid_request",
	Unsupported: "unsupported_feature",
}

var openaiAnthropicResponseCodes = ErrorCodes{
	Upstream: "upstream_error",
	Label:    "Anthropic",
}

var openaiGeminiResponseCodes = ErrorCodes{
	Upstream: "upstream_error",
	Label:    "Gemini",
}

type ConversationManager interface {
	HandleConversation(context.Context, string, string, []byte) (int, []byte, bool, error)
}

type StoredResponseManager interface {
	HandleStoredResponse(context.Context, string, string) (int, []byte, bool, error)
}

type openaiCrossProtocolTranslator interface {
	OpenAIChatToAnthropic(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamCallResponse, error)
	OpenAIChatToAnthropicStream(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamStreamResponse, error)
	OpenAIResponsesToAnthropic(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamCallResponse, error)
	OpenAIResponsesToAnthropicStream(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamStreamResponse, error)
}

type geminiChatCrossProtocolTranslator interface {
	OpenAIChatToGemini(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamCallResponse, error)
}

type geminiChatStreamCrossProtocolTranslator interface {
	OpenAIChatToGeminiStream(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamStreamResponse, error)
}

type geminiResponsesCrossProtocolTranslator interface {
	OpenAIResponsesToGemini(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamCallResponse, error)
}

type geminiResponsesStreamCrossProtocolTranslator interface {
	OpenAIResponsesToGeminiStream(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamStreamResponse, error)
}

func (h *OpenAIHandler) serveAnthropicAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	if h.translator == nil {
		return false, errors.New("cross-protocol translator is not configured")
	}
	if r.Method != http.MethodPost {
		return h.unsupportedAnthropicOperation(w, r, allowFallback)
	}

	switch r.URL.Path {
	case "/v1/chat/completions":
		return h.serveAnthropicChatAttempt(w, r, body, attempt, allowFallback)
	case "/v1/responses":
		return h.serveAnthropicResponsesAttempt(w, r, body, attempt, allowFallback)
	default:
		return h.unsupportedAnthropicOperation(w, r, allowFallback)
	}
}

func (h *OpenAIHandler) unsupportedAnthropicOperation(w http.ResponseWriter, r *http.Request, allowFallback bool) (bool, error) {
	return h.unsupportedUpstreamOperation(w, r, allowFallback, "Anthropic")
}

func openaiHandleCrossProtocolError(w http.ResponseWriter, err error, allowFallback bool) (bool, error) {
	return HandleTranslationError(w, err, allowFallback, openaiOpenAITranslationCodes, writeOpenAIError)
}

// serveGatewayBuffered validates the buffered cross-protocol attempt, sends a
// transport-neutral call to the gateway usecase, then writes the usecase
// result as the HTTP response (validate -> usecase -> respond).
func (h *OpenAIHandler) serveGatewayBuffered(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool, codes ErrorCodes) (bool, error) {
	return serveGatewayBuffered(w, r, body, attempt, allowFallback, codes, provider.ProtocolOpenAI, h.gateway, openaiHandleCrossProtocolError, writeOpenAIError)
}

func (h *OpenAIHandler) serveGeminiAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	if r.Method != http.MethodPost {
		return h.unsupportedGeminiOperation(w, r, allowFallback)
	}

	switch r.URL.Path {
	case "/v1/chat/completions":
		return h.serveGeminiChatAttempt(w, r, body, attempt, allowFallback)
	case "/v1/responses":
		return h.serveGeminiResponsesAttempt(w, r, body, attempt, allowFallback)
	default:
		return h.unsupportedGeminiOperation(w, r, allowFallback)
	}
}

func (h *OpenAIHandler) unsupportedGeminiOperation(w http.ResponseWriter, r *http.Request, allowFallback bool) (bool, error) {
	return h.unsupportedUpstreamOperation(w, r, allowFallback, "Gemini")
}

// unsupportedUpstreamOperation rejects an OpenAI operation with no mapping on
// the named upstream. Pre-commit fallback gets a CompatibilityError; the last
// attempt writes unsupported_feature and commits the response.
func (h *OpenAIHandler) unsupportedUpstreamOperation(w http.ResponseWriter, r *http.Request, allowFallback bool, upstream string) (bool, error) {
	err := llm.CompatibilityError{
		Feature: "operation",
		Reason:  fmt.Sprintf("OpenAI operation %s %s has no %s translation yet", r.Method, r.URL.Path, upstream),
	}
	if allowFallback {
		return false, err
	}
	writeOpenAIError(w, http.StatusBadRequest, "unsupported_feature", err.Error())
	return true, nil
}

// POST /v1/chat/completions: cross-protocol attempts to Anthropic and Gemini
// upstreams, buffered and streaming.
func (h *OpenAIHandler) serveAnthropicChatAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	stream, err := ChatRequestStreams(body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true, nil
	}
	if stream {
		return h.serveAnthropicChatStreamAttempt(w, r, body, attempt, allowFallback)
	}
	if h.gateway != nil && attempt.Target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return h.serveGatewayBuffered(w, r, body, attempt, allowFallback, openaiAnthropicResponseCodes)
	}
	response, err := h.translator.OpenAIChatToAnthropic(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, openaiAnthropicResponseCodes, writeOpenAIError)
}

func (h *OpenAIHandler) serveAnthropicChatStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.OpenAIChatToAnthropicStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedStreamResponse(w, response, allowFallback, openaiAnthropicResponseCodes, writeOpenAIError)
}
func (h *OpenAIHandler) serveGeminiChatAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	stream, err := ChatRequestStreams(body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true, nil
	}
	if stream {
		return h.serveGeminiChatStreamAttempt(w, r, body, attempt, allowFallback)
	}
	return h.serveGeminiChatBufferedAttempt(w, r, body, attempt, allowFallback)
}

func (h *OpenAIHandler) serveGeminiChatStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	translator, ok := h.translator.(geminiChatStreamCrossProtocolTranslator)
	if !ok {
		return false, errors.New("Gemini Chat stream translator is not configured")
	}
	response, err := translator.OpenAIChatToGeminiStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedStreamResponse(w, response, allowFallback, openaiGeminiResponseCodes, writeOpenAIError)
}

func (h *OpenAIHandler) serveGeminiChatBufferedAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	if h.gateway != nil && attempt.Target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return h.serveGatewayBuffered(w, r, body, attempt, allowFallback, openaiGeminiResponseCodes)
	}
	translator, ok := h.translator.(geminiChatCrossProtocolTranslator)
	if !ok {
		return false, errors.New("Gemini Chat cross-protocol translator is not configured")
	}
	response, err := translator.OpenAIChatToGemini(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, openaiGeminiResponseCodes, writeOpenAIError)
}

// POST /v1/responses: cross-protocol attempts to Anthropic and Gemini
// upstreams, buffered and streaming.
func (h *OpenAIHandler) serveAnthropicResponsesAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	stream, err := ResponsesRequestStreams(body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true, nil
	}
	if stream {
		return h.serveAnthropicResponsesStreamAttempt(w, r, body, attempt, allowFallback)
	}

	if h.gateway != nil && attempt.Target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return h.serveGatewayBuffered(w, r, body, attempt, allowFallback, openaiAnthropicResponseCodes)
	}
	response, err := h.translator.OpenAIResponsesToAnthropic(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, openaiAnthropicResponseCodes, writeOpenAIError)
}

func (h *OpenAIHandler) serveAnthropicResponsesStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.OpenAIResponsesToAnthropicStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedStreamResponse(w, response, allowFallback, openaiAnthropicResponseCodes, writeOpenAIError)
}
func (h *OpenAIHandler) serveGeminiResponsesAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	stream, err := ResponsesRequestStreams(body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true, nil
	}
	if stream {
		return h.serveGeminiResponsesStreamAttempt(w, r, body, attempt, allowFallback)
	}
	return h.serveGeminiResponsesBufferedAttempt(w, r, body, attempt, allowFallback)
}

func (h *OpenAIHandler) serveGeminiResponsesStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	translator, ok := h.translator.(geminiResponsesStreamCrossProtocolTranslator)
	if !ok {
		return false, errors.New("Gemini Responses stream translator is not configured")
	}
	response, err := translator.OpenAIResponsesToGeminiStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedStreamResponse(w, response, allowFallback, openaiGeminiResponseCodes, writeOpenAIError)
}

func (h *OpenAIHandler) serveGeminiResponsesBufferedAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	if h.gateway != nil && attempt.Target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return h.serveGatewayBuffered(w, r, body, attempt, allowFallback, openaiGeminiResponseCodes)
	}
	translator, ok := h.translator.(geminiResponsesCrossProtocolTranslator)
	if !ok {
		return false, errors.New("Gemini Responses cross-protocol translator is not configured")
	}
	response, err := translator.OpenAIResponsesToGemini(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := openaiHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, openaiGeminiResponseCodes, writeOpenAIError)
}

// Gateway-hosted OpenAI state: stored responses
// (/v1/responses/*) and conversations (/v1/conversations*). Same-protocol
// upstream passthrough never reaches these helpers.
func (h *OpenAIHandler) serveStoredResponse(w http.ResponseWriter, r *http.Request) bool {
	manager, ok := h.translator.(StoredResponseManager)
	if !ok {
		return false
	}
	status, payload, handled, err := manager.HandleStoredResponse(r.Context(), r.Method, r.URL.Path)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true
	}
	if !handled {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(payload)
	return true
}

func (h *OpenAIHandler) serveConversation(w http.ResponseWriter, r *http.Request) bool {
	manager, ok := h.translator.(ConversationManager)
	if !ok {
		return false
	}
	body, err := ReplayBody(r)
	if err != nil {
		if errors.Is(err, ErrReplayBodyTooLarge) {
			writeOpenAIError(w, http.StatusRequestEntityTooLarge, "request_too_large", err.Error())
			return true
		}
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true
	}
	status, payload, handled, err := manager.HandleConversation(r.Context(), r.Method, r.URL.Path, body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true
	}
	if !handled {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(payload)
	return true
}

func decodeChatContent(raw json.RawMessage) ([]llm.ContentBlock, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '"' {
		text, err := decodeContentString(raw)
		if err != nil {
			return nil, err
		}
		return []llm.ContentBlock{llm.TextBlock{Text: text}}, nil
	}

	var parts []chatContentPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, fmt.Errorf("decode chat content: %w", err)
	}
	blocks := make([]llm.ContentBlock, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case "text", "input_text":
			blocks = append(blocks, llm.TextBlock{Text: part.Text})
		case "image_url", "input_image":
			if part.ImageURL == nil {
				return nil, fmt.Errorf("image content is missing image_url")
			}
			blocks = append(blocks, llm.ImageBlock{Source: decodeImageURL(part.ImageURL.URL)})
		default:
			return nil, fmt.Errorf("unsupported chat content type %q", part.Type)
		}
	}
	return blocks, nil
}

func decodeContentString(raw json.RawMessage) (string, error) {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return "", fmt.Errorf("decode content string: %w", err)
	}
	return text, nil
}

func encodeChatContent(blocks []llm.ContentBlock) (json.RawMessage, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	if len(blocks) == 1 {
		if text, ok := blocks[0].(llm.TextBlock); ok {
			return json.Marshal(text.Text)
		}
	}

	parts := make([]chatContentPart, 0, len(blocks))
	for _, block := range blocks {
		switch value := block.(type) {
		case llm.TextBlock:
			parts = append(parts, chatContentPart{Type: "text", Text: value.Text})
		case llm.ImageBlock:
			url, err := encodeImageURL(value.Source)
			if err != nil {
				return nil, err
			}
			parts = append(parts, chatContentPart{Type: "image_url", ImageURL: &chatImageURL{URL: url}})
		case llm.DocumentBlock:
			return nil, fmt.Errorf("chat codec does not support document blocks")
		case llm.ReasoningBlock:
			return nil, fmt.Errorf("chat codec does not support reasoning content blocks")
		default:
			return nil, fmt.Errorf("unsupported canonical content block %T", block)
		}
	}
	return json.Marshal(parts)
}

func DecodeChatRequest(data []byte) (llm.Request, error) {
	var wire chatRequest
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Request{}, fmt.Errorf("decode chat request: %w", err)
	}

	metadata, err := chatMetadata(data)
	if err != nil {
		return llm.Request{}, err
	}
	request := llm.Request{
		Model:           wire.Model,
		Temperature:     wire.Temperature,
		TopP:            wire.TopP,
		MaxOutputTokens: wire.MaxCompletionTokens,
		Metadata:        metadata,
	}
	if request.MaxOutputTokens == nil {
		request.MaxOutputTokens = wire.MaxTokens
	}
	if wire.ReasoningEffort != "" {
		request.Reasoning = &llm.ReasoningConfig{Enabled: true, Effort: wire.ReasoningEffort}
	}
	if request.Stop, err = decodeChatStop(wire.Stop); err != nil {
		return llm.Request{}, err
	}
	if err := decodeChatMessages(&request, wire.Messages); err != nil {
		return llm.Request{}, err
	}
	decodeChatTools(&request, wire.Tools)
	if err := decodeChatOptions(&request, wire); err != nil {
		return llm.Request{}, err
	}
	if err := request.Validate(); err != nil {
		return llm.Request{}, fmt.Errorf("validate chat request: %w", err)
	}
	return request, nil
}

func chatMetadata(data []byte) (map[string]json.RawMessage, error) {
	metadata, err := TopLevelMetadata(data,
		"model", "messages", "tools", "tool_choice", "parallel_tool_calls", "max_completion_tokens",
		"max_tokens", "temperature", "top_p", "stop", "response_format", "reasoning_effort",
	)
	if err != nil {
		return nil, fmt.Errorf("decode chat metadata: %w", err)
	}
	if metadata == nil {
		metadata = make(map[string]json.RawMessage)
	}
	return metadata, nil
}

func decodeChatOptions(request *llm.Request, wire chatRequest) error {
	if RawNonNull(wire.ToolChoice) {
		choice, err := decodeChatToolChoice(wire.ToolChoice)
		if err != nil {
			return err
		}
		request.ToolChoice = choice
	}
	if wire.ParallelToolCalls != nil && !*wire.ParallelToolCalls {
		if request.ToolChoice == nil {
			request.ToolChoice = &llm.ToolChoice{Mode: llm.ToolChoiceAuto}
		}
		request.ToolChoice.DisableParallel = true
	}
	if RawNonNull(wire.ResponseFormat) {
		format, err := decodeChatResponseFormat(wire.ResponseFormat)
		if err != nil {
			return err
		}
		request.ResponseFormat = format
	}
	return nil
}

func decodeChatTools(request *llm.Request, tools []chatTool) {
	for _, tool := range tools {
		if tool.Type != "" && tool.Type != "function" {
			continue
		}
		request.Tools = append(request.Tools, llm.Tool{
			Name:        tool.Function.Name,
			Description: tool.Function.Description,
			InputSchema: CloneRaw(tool.Function.Parameters),
		})
	}
}

func EncodeChatRequest(request llm.Request) ([]byte, error) {
	if err := request.Validate(); err != nil {
		return nil, fmt.Errorf("validate canonical request: %w", err)
	}

	wire := chatRequest{
		Model:               request.Model,
		MaxCompletionTokens: request.MaxOutputTokens,
		Temperature:         request.Temperature,
		TopP:                request.TopP,
	}
	if request.Reasoning != nil {
		wire.ReasoningEffort = request.Reasoning.Effort
	}
	for _, message := range request.Messages {
		encoded, err := encodeChatMessage(message)
		if err != nil {
			return nil, err
		}
		wire.Messages = append(wire.Messages, encoded...)
	}
	for _, tool := range request.Tools {
		wire.Tools = append(wire.Tools, chatTool{
			Type: "function",
			Function: chatToolFunction{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  CloneRaw(tool.InputSchema),
			},
		})
	}

	var err error
	if wire.Stop, err = encodeChatStop(request.Stop); err != nil {
		return nil, err
	}
	if wire.ToolChoice, err = encodeChatToolChoice(request.ToolChoice); err != nil {
		return nil, err
	}
	if request.ToolChoice != nil && request.ToolChoice.DisableParallel {
		parallel := false
		wire.ParallelToolCalls = &parallel
	}
	if wire.ResponseFormat, err = encodeChatResponseFormat(request.ResponseFormat); err != nil {
		return nil, err
	}

	known, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode chat request: %w", err)
	}
	return MergeMetadata(known, request.Metadata)
}

func flattenText(blocks []llm.ContentBlock) (string, error) {
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		text, ok := block.(llm.TextBlock)
		if !ok {
			return "", fmt.Errorf("chat tool results currently support text content only")
		}
		parts = append(parts, text.Text)
	}
	return strings.Join(parts, "\n"), nil
}

func decodeImageURL(value string) llm.MediaSource {
	if strings.HasPrefix(value, "data:") {
		if mediaType, data, ok := parseDataURL(value); ok {
			return llm.MediaSource{Type: llm.MediaSourceBase64, MediaType: mediaType, Data: data}
		}
	}
	return llm.MediaSource{Type: llm.MediaSourceURL, URL: value}
}

func encodeImageURL(source llm.MediaSource) (string, error) {
	switch source.Type {
	case llm.MediaSourceURL:
		return source.URL, nil
	case llm.MediaSourceBase64:
		if _, err := base64.StdEncoding.DecodeString(source.Data); err != nil {
			return "", fmt.Errorf("invalid base64 image data: %w", err)
		}
		return "data:" + source.MediaType + ";base64," + source.Data, nil
	default:
		return "", fmt.Errorf("chat codec does not support media source %q", source.Type)
	}
}

func parseDataURL(value string) (string, string, bool) {
	header, data, ok := strings.Cut(value, ",")
	if !ok || !strings.HasSuffix(header, ";base64") {
		return "", "", false
	}
	mediaType := strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64")
	if mediaType == "" || data == "" {
		return "", "", false
	}
	return mediaType, data, true
}

func decodeChatMessages(request *llm.Request, messages []chatMessage) error {
	for _, message := range messages {
		decoded, err := decodeChatMessage(message)
		if err != nil {
			return err
		}
		request.Messages = append(request.Messages, decoded...)
	}
	return nil
}

func decodeChatMessage(message chatMessage) ([]llm.Message, error) {
	if message.Role == "tool" {
		text, err := decodeContentString(message.Content)
		if err != nil {
			return nil, err
		}
		return []llm.Message{{
			Role: llm.RoleUser,
			Content: []llm.ContentBlock{llm.ToolResultBlock{
				ToolCallID: message.ToolCallID,
				Content:    []llm.ContentBlock{llm.TextBlock{Text: text}},
			}},
		}}, nil
	}

	role, err := decodeChatRole(message.Role)
	if err != nil {
		return nil, err
	}
	blocks, err := decodeChatContent(message.Content)
	if err != nil {
		return nil, err
	}
	for _, call := range message.ToolCalls {
		arguments := []byte(call.Function.Arguments)
		if len(arguments) == 0 {
			arguments = []byte(`{}`)
		}
		blocks = append(blocks, llm.ToolCallBlock{ID: call.ID, Name: call.Function.Name, Arguments: arguments})
	}
	return []llm.Message{{Role: role, Name: message.Name, Content: blocks}}, nil
}

func encodeChatMessage(message llm.Message) ([]chatMessage, error) {
	var normal []llm.ContentBlock
	var results []llm.ToolResultBlock
	var calls []chatToolCall
	for _, block := range message.Content {
		switch value := block.(type) {
		case llm.ToolResultBlock:
			results = append(results, value)
		case llm.ToolCallBlock:
			calls = append(calls, chatToolCall{
				ID:       value.ID,
				Type:     "function",
				Function: chatToolFunction{Name: value.Name, Arguments: string(value.Arguments)},
			})
		default:
			normal = append(normal, block)
		}
	}

	var encoded []chatMessage
	if len(normal) != 0 || len(calls) != 0 || len(results) == 0 {
		content, err := encodeChatContent(normal)
		if err != nil {
			return nil, err
		}
		encoded = append(encoded, chatMessage{
			Role: string(message.Role), Name: message.Name, Content: content, ToolCalls: calls,
		})
	}
	for _, result := range results {
		text, err := flattenText(result.Content)
		if err != nil {
			return nil, err
		}
		content, _ := json.Marshal(text)
		encoded = append(encoded, chatMessage{Role: "tool", ToolCallID: result.ToolCallID, Content: content})
	}
	return encoded, nil
}

var chatRoles = map[string]llm.Role{
	"system":    llm.RoleSystem,
	"developer": llm.RoleDeveloper,
	"user":      llm.RoleUser,
	"assistant": llm.RoleAssistant,
}

func decodeChatRole(role string) (llm.Role, error) {
	return DecodeRole(role, "chat", chatRoles)
}

func decodeChatToolChoice(raw json.RawMessage) (*llm.ToolChoice, error) {
	var mode string
	if err := json.Unmarshal(raw, &mode); err == nil {
		switch mode {
		case "auto":
			return &llm.ToolChoice{Mode: llm.ToolChoiceAuto}, nil
		case "required":
			return &llm.ToolChoice{Mode: llm.ToolChoiceRequired}, nil
		case "none":
			return &llm.ToolChoice{Mode: llm.ToolChoiceNone}, nil
		}
	}
	var named struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &named); err != nil || named.Type != "function" || named.Function.Name == "" {
		return nil, fmt.Errorf("unsupported chat tool_choice")
	}
	return &llm.ToolChoice{Mode: llm.ToolChoiceNamed, Name: named.Function.Name}, nil
}

func encodeChatToolChoice(choice *llm.ToolChoice) (json.RawMessage, error) {
	if choice == nil {
		return nil, nil
	}
	switch choice.Mode {
	case llm.ToolChoiceAuto, llm.ToolChoiceRequired, llm.ToolChoiceNone:
		return json.Marshal(string(choice.Mode))
	case llm.ToolChoiceNamed:
		return json.Marshal(map[string]any{"type": "function", "function": map[string]string{"name": choice.Name}})
	default:
		return nil, fmt.Errorf("unsupported canonical tool choice %q", choice.Mode)
	}
}

func decodeChatStop(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return []string{single}, nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		return nil, fmt.Errorf("decode chat stop: %w", err)
	}
	return many, nil
}

func encodeChatStop(stop []string) (json.RawMessage, error) {
	if len(stop) == 0 {
		return nil, nil
	}
	if len(stop) == 1 {
		return json.Marshal(stop[0])
	}
	return json.Marshal(stop)
}

type chatCompletionResponse struct {
	ID      string                 `json:"id"`
	Object  string                 `json:"object"`
	Created int64                  `json:"created"`
	Model   string                 `json:"model"`
	Choices []chatCompletionChoice `json:"choices"`
	Usage   *chatCompletionUsage   `json:"usage,omitempty"`
}

type chatCompletionChoice struct {
	Index        int         `json:"index"`
	Message      chatMessage `json:"message"`
	FinishReason string      `json:"finish_reason"`
}

type chatCompletionUsage struct {
	PromptTokens            int64                   `json:"prompt_tokens"`
	CompletionTokens        int64                   `json:"completion_tokens"`
	TotalTokens             int64                   `json:"total_tokens"`
	PromptTokensDetails     *promptTokenDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *completionTokenDetails `json:"completion_tokens_details,omitempty"`
}

type promptTokenDetails struct {
	CachedTokens int64 `json:"cached_tokens,omitempty"`
}

type completionTokenDetails struct {
	ReasoningTokens int64 `json:"reasoning_tokens,omitempty"`
}

func DecodeChatResponse(data []byte) (llm.Response, error) {
	var wire chatCompletionResponse
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Response{}, fmt.Errorf("decode OpenAI chat response: %w", err)
	}
	if len(wire.Choices) != 1 {
		return llm.Response{}, fmt.Errorf("OpenAI chat response has %d choices; cross-protocol translation requires exactly one", len(wire.Choices))
	}

	messages, err := decodeChatMessage(wire.Choices[0].Message)
	if err != nil {
		return llm.Response{}, fmt.Errorf("decode OpenAI assistant message: %w", err)
	}
	if len(messages) != 1 || messages[0].Role != llm.RoleAssistant {
		return llm.Response{}, fmt.Errorf("OpenAI chat response did not contain one assistant message")
	}

	response := llm.Response{
		ID:         wire.ID,
		Model:      wire.Model,
		Content:    messages[0].Content,
		StopReason: decodeChatFinishReason(wire.Choices[0].FinishReason),
	}
	if wire.Usage != nil {
		response.Usage = usageFromCompletion(wire.Usage)
	}
	return response, nil
}

func EncodeChatResponse(response llm.Response) ([]byte, error) {
	messages, err := encodeChatMessage(llm.Message{Role: llm.RoleAssistant, Content: response.Content})
	if err != nil {
		return nil, fmt.Errorf("encode OpenAI assistant message: %w", err)
	}
	if len(messages) != 1 || messages[0].Role != "assistant" {
		return nil, fmt.Errorf("canonical response cannot be represented as one OpenAI assistant message")
	}
	finishReason, err := encodeChatFinishReason(response.StopReason)
	if err != nil {
		return nil, err
	}

	usage := completionUsage(response.Usage)

	wire := chatCompletionResponse{
		ID:      response.ID,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   response.Model,
		Choices: []chatCompletionChoice{{
			Index:        0,
			Message:      messages[0],
			FinishReason: finishReason,
		}},
		Usage: usage,
	}
	known, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode OpenAI chat response: %w", err)
	}
	return MergeMetadata(known, response.Metadata)
}

var chatFinishReasons = map[string]llm.StopReason{
	"stop":           llm.StopReasonEndTurn,
	"length":         llm.StopReasonMaxTokens,
	"tool_calls":     llm.StopReasonToolUse,
	"function_call":  llm.StopReasonToolUse,
	"content_filter": llm.StopReasonContentBlock,
}

var chatFinishReasonValues = map[llm.StopReason]string{
	llm.StopReasonEndTurn:      "stop",
	llm.StopReasonStopSequence: "stop",
	llm.StopReasonMaxTokens:    "length",
	llm.StopReasonToolUse:      "tool_calls",
	llm.StopReasonContentBlock: "content_filter",
}

func decodeChatFinishReason(reason string) llm.StopReason {
	return DecodeStopReason(reason, chatFinishReasons)
}

func encodeChatFinishReason(reason llm.StopReason) (string, error) {
	return EncodeStopReason(reason, "for OpenAI chat response", chatFinishReasonValues)
}

func usageFromCompletion(usage *chatCompletionUsage) llm.Usage {
	result := llm.Usage{
		InputTokens:  usage.PromptTokens,
		OutputTokens: usage.CompletionTokens,
	}
	if usage.PromptTokensDetails != nil {
		result.CacheReadTokens = usage.PromptTokensDetails.CachedTokens
	}
	if usage.CompletionTokensDetails != nil {
		result.ReasoningTokens = usage.CompletionTokensDetails.ReasoningTokens
	}
	return result
}

func completionUsage(usage llm.Usage) *chatCompletionUsage {
	wire := &chatCompletionUsage{
		PromptTokens:     usage.InputTokens,
		CompletionTokens: usage.OutputTokens,
		TotalTokens:      usage.InputTokens + usage.OutputTokens,
	}
	if usage.CacheReadTokens != 0 {
		wire.PromptTokensDetails = &promptTokenDetails{CachedTokens: usage.CacheReadTokens}
	}
	if usage.ReasoningTokens != 0 {
		wire.CompletionTokensDetails = &completionTokenDetails{ReasoningTokens: usage.ReasoningTokens}
	}
	return wire
}

func decodeChatResponseFormat(raw json.RawMessage) (*llm.ResponseFormat, error) {
	var format struct {
		Type       string `json:"type"`
		JSONSchema struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Schema      json.RawMessage `json:"schema"`
			Strict      bool            `json:"strict"`
		} `json:"json_schema"`
	}
	if err := json.Unmarshal(raw, &format); err != nil {
		return nil, fmt.Errorf("decode response_format: %w", err)
	}
	if format.Type != "json_schema" {
		return nil, nil
	}
	return &llm.ResponseFormat{
		Name:        format.JSONSchema.Name,
		Description: format.JSONSchema.Description,
		JSONSchema:  CloneRaw(format.JSONSchema.Schema),
		Strict:      format.JSONSchema.Strict,
	}, nil
}

func encodeChatResponseFormat(format *llm.ResponseFormat) (json.RawMessage, error) {
	if format == nil {
		return nil, nil
	}
	name := format.Name
	if name == "" {
		name = "structured_output"
	}
	return json.Marshal(map[string]any{
		"type": "json_schema",
		"json_schema": map[string]any{
			"name":        name,
			"description": format.Description,
			"schema":      json.RawMessage(format.JSONSchema),
			"strict":      format.Strict,
		},
	})
}

type chatStreamChunk struct {
	ID      string               `json:"id"`
	Object  string               `json:"object,omitempty"`
	Model   string               `json:"model"`
	Choices []chatStreamChoice   `json:"choices"`
	Usage   *chatCompletionUsage `json:"usage,omitempty"`
}

type chatStreamChoice struct {
	Index        int             `json:"index"`
	Delta        chatStreamDelta `json:"delta"`
	FinishReason *string         `json:"finish_reason"`
}

type chatStreamDelta struct {
	Role      string               `json:"role,omitempty"`
	Content   *string              `json:"content,omitempty"`
	ToolCalls []chatStreamToolCall `json:"tool_calls,omitempty"`
}

type chatStreamToolCall struct {
	Index    int                    `json:"index"`
	ID       string                 `json:"id,omitempty"`
	Type     string                 `json:"type,omitempty"`
	Function chatStreamToolFunction `json:"function,omitempty"`
}

type chatStreamToolFunction struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

func ChatRequestStreams(data []byte) (bool, error) {
	stream, err := StreamFlag(data)
	if err != nil {
		return false, fmt.Errorf("decode OpenAI stream flag: %w", err)
	}
	return stream, nil
}

func DecodeChatStream(r io.Reader, emit func(llm.StreamEvent) error) error {
	started := false
	done := false
	stopSeen := false
	var pendingStop llm.StopReason
	textBlock := -1
	nextBlock := 0
	toolBlocks := make(map[int]int)
	openBlocks := make(map[int]struct{})

	err := Decode(r, func(event llm.Event) error {
		if string(event.Data) == "[DONE]" {
			done = true
			if pendingStop == "" || pendingStop == llm.StopReasonUnknown {
				return fmt.Errorf("OpenAI stream ended without a supported finish_reason")
			}
			if err := closeOpenBlocks(openBlocks, emit); err != nil {
				return err
			}
			stopSeen = true
			return emit(llm.StreamEvent{Type: llm.StreamEventResponseStop, StopReason: pendingStop})
		}
		if len(event.Data) == 0 {
			return nil
		}

		var chunk chatStreamChunk
		if err := json.Unmarshal(event.Data, &chunk); err != nil {
			return fmt.Errorf("decode OpenAI stream chunk: %w", err)
		}
		if !started {
			started = true
			if err := emit(llm.StreamEvent{
				Type:       llm.StreamEventResponseStart,
				ResponseID: chunk.ID,
				Model:      chunk.Model,
			}); err != nil {
				return err
			}
		}

		if chunk.Usage != nil {
			usage := usageFromCompletion(chunk.Usage)
			if err := emit(llm.StreamEvent{Type: llm.StreamEventUsage, Usage: &usage}); err != nil {
				return err
			}
		}

		for _, choice := range chunk.Choices {
			if choice.Index != 0 {
				return fmt.Errorf("OpenAI stream choice index %d is unsupported", choice.Index)
			}
			if choice.Delta.Content != nil {
				if textBlock < 0 {
					textBlock = nextBlock
					nextBlock++
					openBlocks[textBlock] = struct{}{}
					if err := emit(llm.StreamEvent{
						Type:  llm.StreamEventContentStart,
						Index: textBlock,
						Block: llm.TextBlock{},
					}); err != nil {
						return err
					}
				}
				if *choice.Delta.Content != "" {
					if err := emit(llm.StreamEvent{
						Type:      llm.StreamEventTextDelta,
						Index:     textBlock,
						TextDelta: *choice.Delta.Content,
					}); err != nil {
						return err
					}
				}
			}

			for _, call := range choice.Delta.ToolCalls {
				blockIndex, exists := toolBlocks[call.Index]
				if !exists {
					blockIndex = nextBlock
					nextBlock++
					toolBlocks[call.Index] = blockIndex
					openBlocks[blockIndex] = struct{}{}
					arguments := json.RawMessage(`{}`)
					if err := emit(llm.StreamEvent{
						Type:  llm.StreamEventToolCallStart,
						Index: blockIndex,
						Block: llm.ToolCallBlock{
							ID:        call.ID,
							Name:      call.Function.Name,
							Arguments: arguments,
						},
					}); err != nil {
						return err
					}
				}
				if call.Function.Arguments != "" {
					if err := emit(llm.StreamEvent{
						Type:  llm.StreamEventToolCallDelta,
						Index: blockIndex,
						ToolCallDelta: &llm.ToolCallDelta{
							ArgumentsDelta: call.Function.Arguments,
						},
					}); err != nil {
						return err
					}
				}
			}

			if choice.FinishReason != nil {
				pendingStop = decodeChatFinishReason(*choice.FinishReason)
				if pendingStop == llm.StopReasonUnknown {
					return fmt.Errorf("unsupported OpenAI finish_reason %q", *choice.FinishReason)
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if started && !done && !stopSeen {
		return fmt.Errorf("OpenAI stream ended before [DONE]")
	}
	return nil
}

func closeOpenBlocks(open map[int]struct{}, emit func(llm.StreamEvent) error) error {
	indexes := make([]int, 0, len(open))
	for index := range open {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	for _, index := range indexes {
		if err := emit(llm.StreamEvent{Type: llm.StreamEventContentStop, Index: index}); err != nil {
			return err
		}
		delete(open, index)
	}
	return nil
}

type ChatStreamEncoder struct {
	w            io.Writer
	includeUsage bool
	id           string
	model        string
	started      bool
	stopped      bool
	latestUsage  *llm.Usage
	toolIndexes  map[int]int
	nextTool     int
}

func NewChatStreamEncoder(w io.Writer, includeUsage bool) *ChatStreamEncoder {
	return &ChatStreamEncoder{
		w:            w,
		includeUsage: includeUsage,
		toolIndexes:  make(map[int]int),
	}
}

func (e *ChatStreamEncoder) Encode(event llm.StreamEvent) error {
	switch event.Type {
	case llm.StreamEventResponseStart:
		e.id = event.ResponseID
		e.model = event.Model
		e.started = true
		return e.writeChoice(chatStreamDelta{Role: "assistant"}, nil)

	case llm.StreamEventTextDelta:
		text := event.TextDelta
		return e.writeChoice(chatStreamDelta{Content: &text}, nil)

	case llm.StreamEventToolCallStart:
		block, ok := event.Block.(llm.ToolCallBlock)
		if !ok {
			return fmt.Errorf("tool_call_start block is %T", event.Block)
		}
		toolIndex, ok := e.toolIndexes[event.Index]
		if !ok {
			toolIndex = e.nextTool
			e.nextTool++
			e.toolIndexes[event.Index] = toolIndex
		}
		return e.writeChoice(chatStreamDelta{ToolCalls: []chatStreamToolCall{{
			Index: toolIndex,
			ID:    block.ID,
			Type:  "function",
			Function: chatStreamToolFunction{
				Name: block.Name,
			},
		}}}, nil)

	case llm.StreamEventToolCallDelta:
		if event.ToolCallDelta == nil {
			return fmt.Errorf("tool_call_delta is missing delta payload")
		}
		toolIndex, ok := e.toolIndexes[event.Index]
		if !ok {
			return fmt.Errorf("tool_call_delta for unopened block %d", event.Index)
		}
		return e.writeChoice(chatStreamDelta{ToolCalls: []chatStreamToolCall{{
			Index: toolIndex,
			Function: chatStreamToolFunction{
				Arguments: event.ToolCallDelta.ArgumentsDelta,
			},
		}}}, nil)

	case llm.StreamEventUsage:
		if event.Usage != nil {
			copy := *event.Usage
			e.latestUsage = &copy
		}
		return nil

	case llm.StreamEventResponseStop:
		finish, err := encodeChatFinishReason(event.StopReason)
		if err != nil {
			return err
		}
		if err := e.writeChoice(chatStreamDelta{}, &finish); err != nil {
			return err
		}
		if e.includeUsage && e.latestUsage != nil {
			if err := e.writeUsage(*e.latestUsage); err != nil {
				return err
			}
		}
		e.stopped = true
		return Write(e.w, llm.Event{Data: []byte("[DONE]")})

	case llm.StreamEventContentStart, llm.StreamEventContentStop:
		return nil
	case llm.StreamEventReasoningDelta:
		return fmt.Errorf("reasoning stream events are not supported by Chat Completions translation")
	case llm.StreamEventError:
		return fmt.Errorf("upstream stream error cannot be represented as a Chat Completions chunk")
	default:
		return fmt.Errorf("unsupported canonical stream event %q", event.Type)
	}
}

func (e *ChatStreamEncoder) writeChoice(delta chatStreamDelta, finish *string) error {
	chunk := chatStreamChunk{
		ID:     e.id,
		Object: "chat.completion.chunk",
		Model:  e.model,
		Choices: []chatStreamChoice{{
			Index:        0,
			Delta:        delta,
			FinishReason: finish,
		}},
	}
	return WriteJSON(e.w, "", chunk)
}

func (e *ChatStreamEncoder) writeUsage(usage llm.Usage) error {
	chunk := chatStreamChunk{
		ID:      e.id,
		Object:  "chat.completion.chunk",
		Model:   e.model,
		Choices: []chatStreamChoice{},
		Usage:   completionUsage(usage),
	}
	return WriteJSON(e.w, "", chunk)
}

type chatRequest struct {
	Model               string          `json:"model"`
	Messages            []chatMessage   `json:"messages"`
	Tools               []chatTool      `json:"tools,omitempty"`
	ToolChoice          json.RawMessage `json:"tool_choice,omitempty"`
	ParallelToolCalls   *bool           `json:"parallel_tool_calls,omitempty"`
	MaxCompletionTokens *int            `json:"max_completion_tokens,omitempty"`
	MaxTokens           *int            `json:"max_tokens,omitempty"`
	Temperature         *float64        `json:"temperature,omitempty"`
	TopP                *float64        `json:"top_p,omitempty"`
	Stop                json.RawMessage `json:"stop,omitempty"`
	ResponseFormat      json.RawMessage `json:"response_format,omitempty"`
	ReasoningEffort     string          `json:"reasoning_effort,omitempty"`
}

type chatMessage struct {
	Role       string          `json:"role"`
	Name       string          `json:"name,omitempty"`
	Content    json.RawMessage `json:"content,omitempty"`
	ToolCalls  []chatToolCall  `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
}

type chatContentPart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *chatImageURL `json:"image_url,omitempty"`
}

type chatImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type chatToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function chatToolFunction `json:"function"`
}

type chatToolFunction struct {
	Name        string          `json:"name"`
	Arguments   string          `json:"arguments,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Description string          `json:"description,omitempty"`
	Strict      bool            `json:"strict,omitempty"`
}

type chatTool struct {
	Type     string           `json:"type"`
	Function chatToolFunction `json:"function"`
}

func DecodeConversationItems(raw json.RawMessage) ([]llm.Message, error) {
	return decodeResponsesInput(raw)
}

// requestModel resolves query-carried models first, as used by the
// Realtime WebSocket endpoint, then inspects the top-level JSON
// model field while reconstructing the exact bytes consumed by
// the decoder plus the unread remainder. The forwarder therefore
// receives the original wire body.
func openaiRequestModel(r *http.Request) string {
	return PeekModel(r, "model")
}

type RealtimeCrossProtocolTranslator interface {
	ServeOpenAIRealtimeToGemini(http.ResponseWriter, *http.Request, provider.Target, string, string) error
}

func isRealtimeWebSocketRequest(r *http.Request) bool {
	if r == nil || r.Method != http.MethodGet || r.URL.Path != "/v1/realtime" {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return false
	}
	for _, token := range strings.Split(r.Header.Get("Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
			return true
		}
	}
	return false
}

func (h *OpenAIHandler) serveRealtimeWebSocket(w http.ResponseWriter, r *http.Request, plan provider.Plan, requestedModel string) {
	var lastErr error
	for i, attempt := range plan.Attempts {
		switch attempt.Target.EffectiveProtocol() {
		case provider.ProtocolOpenAI:
			attemptRequest := r
			if attempt.Model != requestedModel {
				attemptRequest = cloneWithQueryModel(r, attempt.Model)
			}
			allowFallback := i < len(plan.Attempts)-1
			if err := h.forwarder.ServeHTTPTo(w, attemptRequest, attempt.Target, allowFallback); err != nil {
				lastErr = err
				continue
			}
			return

		case provider.ProtocolGemini:
			if h.realtimeTranslator == nil {
				lastErr = errors.New("Realtime Gemini translator is not configured")
				continue
			}
			if err := h.realtimeTranslator.ServeOpenAIRealtimeToGemini(w, r, attempt.Target, requestedModel, attempt.Model); err != nil {
				lastErr = err
				continue
			}
			return

		default:
			lastErr = fmt.Errorf("Realtime WebSocket translation to %s is not implemented", attempt.Target.EffectiveProtocol())
		}
	}

	if lastErr == nil {
		lastErr = errors.New("all Realtime WebSocket upstream attempts were incompatible")
	}
	writeOpenAIError(w, http.StatusBadGateway, "upstream_error", lastErr.Error())
}

func cloneWithQueryModel(r *http.Request, model string) *http.Request {
	clone := r.Clone(r.Context())
	clone.Header = r.Header.Clone()
	urlCopy := *r.URL
	query := urlCopy.Query()
	query.Set("model", model)
	urlCopy.RawQuery = query.Encode()
	clone.URL = &urlCopy
	return clone
}

const openAIRealtimePCM16MediaType = "audio/pcm;rate=24000"

type realtimeEventEnvelope struct {
	Type     string          `json:"type"`
	EventID  string          `json:"event_id"`
	Session  json.RawMessage `json:"session"`
	Item     json.RawMessage `json:"item"`
	Audio    string          `json:"audio"`
	Response json.RawMessage `json:"response"`
}

type realtimeSessionWire struct {
	Model             string             `json:"model"`
	Instructions      string             `json:"instructions"`
	Modalities        []string           `json:"modalities"`
	OutputModalities  []string           `json:"output_modalities"`
	InputAudioFormat  string             `json:"input_audio_format"`
	OutputAudioFormat string             `json:"output_audio_format"`
	Tools             []realtimeToolWire `json:"tools"`
	ToolChoice        json.RawMessage    `json:"tool_choice"`
}

type realtimeToolWire struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type realtimeNamedToolChoiceWire struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}

type realtimeItemWire struct {
	Type    string            `json:"type"`
	Role    string            `json:"role"`
	Content []json.RawMessage `json:"content"`
	CallID  string            `json:"call_id"`
	Output  string            `json:"output"`
}

type realtimeTextPartWire struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func DecodeRealtimeEvent(data []byte) (llm.RealtimeEvent, error) {
	var wire realtimeEventEnvelope
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.RealtimeEvent{}, fmt.Errorf("decode OpenAI Realtime event: %w", err)
	}
	if wire.Type == "" {
		return llm.RealtimeEvent{}, fmt.Errorf("decode OpenAI Realtime event: missing type")
	}

	event := llm.RealtimeEvent{
		Type:     realtimeEventType(wire.Type),
		EventID:  wire.EventID,
		WireType: wire.Type,
		Session:  CloneRaw(wire.Session),
		Item:     CloneRaw(wire.Item),
		Audio:    wire.Audio,
		Response: CloneRaw(wire.Response),
	}
	if len(wire.Session) != 0 {
		session, err := decodeRealtimeSession(wire.Session)
		if err != nil {
			return llm.RealtimeEvent{}, err
		}
		event.SessionConfig = session
	}
	if len(wire.Item) != 0 {
		message, toolResult, err := decodeRealtimeItem(wire.Item)
		if err != nil {
			return llm.RealtimeEvent{}, err
		}
		event.Message = message
		event.ToolResult = toolResult
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return llm.RealtimeEvent{}, fmt.Errorf("decode OpenAI Realtime event fields: %w", err)
	}
	delete(fields, "type")
	delete(fields, "event_id")
	delete(fields, "session")
	delete(fields, "item")
	delete(fields, "audio")
	delete(fields, "response")
	if len(fields) != 0 {
		event.Metadata = fields
	}
	return event, nil
}

func decodeRealtimeSession(data json.RawMessage) (*llm.RealtimeSessionConfig, error) {
	var wire realtimeSessionWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, fmt.Errorf("decode OpenAI Realtime session: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, fmt.Errorf("decode OpenAI Realtime session fields: %w", err)
	}
	delete(fields, "model")
	delete(fields, "instructions")
	delete(fields, "modalities")
	delete(fields, "output_modalities")
	delete(fields, "input_audio_format")
	delete(fields, "output_audio_format")
	delete(fields, "tools")
	delete(fields, "tool_choice")

	modalities := append([]string(nil), wire.OutputModalities...)
	if len(modalities) == 0 {
		modalities = append(modalities, wire.Modalities...)
	}
	session := &llm.RealtimeSessionConfig{
		Model:            wire.Model,
		Instructions:     wire.Instructions,
		OutputModalities: modalities,
	}
	if wire.InputAudioFormat != "" {
		if wire.InputAudioFormat != "pcm16" {
			return nil, fmt.Errorf("decode OpenAI Realtime session: unsupported input_audio_format %q", wire.InputAudioFormat)
		}
		session.InputAudioMediaType = openAIRealtimePCM16MediaType
	}
	if wire.OutputAudioFormat != "" {
		if wire.OutputAudioFormat != "pcm16" {
			return nil, fmt.Errorf("decode OpenAI Realtime session: unsupported output_audio_format %q", wire.OutputAudioFormat)
		}
		session.OutputAudioMediaType = openAIRealtimePCM16MediaType
	}
	for _, tool := range wire.Tools {
		if tool.Type != "function" {
			return nil, fmt.Errorf("decode OpenAI Realtime session: unsupported tool type %q", tool.Type)
		}
		if tool.Name == "" || len(tool.Parameters) == 0 || !json.Valid(tool.Parameters) {
			return nil, fmt.Errorf("decode OpenAI Realtime session: invalid function tool")
		}
		session.Tools = append(session.Tools, llm.Tool{
			Name:        tool.Name,
			Description: tool.Description,
			InputSchema: CloneRaw(tool.Parameters),
		})
	}
	if RawNonNull(wire.ToolChoice) {
		choice, err := decodeRealtimeToolChoice(wire.ToolChoice)
		if err != nil {
			return nil, err
		}
		session.ToolChoice = choice
	}
	if len(fields) != 0 {
		session.Metadata = fields
	}
	return session, nil
}

func decodeRealtimeToolChoice(data json.RawMessage) (*llm.ToolChoice, error) {
	var mode string
	if err := json.Unmarshal(data, &mode); err == nil {
		switch mode {
		case "auto":
			return &llm.ToolChoice{Mode: llm.ToolChoiceAuto}, nil
		case "required":
			return &llm.ToolChoice{Mode: llm.ToolChoiceRequired}, nil
		case "none":
			return &llm.ToolChoice{Mode: llm.ToolChoiceNone}, nil
		default:
			return nil, fmt.Errorf("decode OpenAI Realtime tool_choice: unsupported mode %q", mode)
		}
	}

	var wire realtimeNamedToolChoiceWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, fmt.Errorf("decode OpenAI Realtime tool_choice: %w", err)
	}
	if wire.Type != "function" {
		return nil, fmt.Errorf("decode OpenAI Realtime tool_choice: unsupported type %q", wire.Type)
	}
	name := wire.Name
	if name == "" {
		name = wire.Function.Name
	}
	if name == "" {
		return nil, fmt.Errorf("decode OpenAI Realtime tool_choice: missing function name")
	}
	return &llm.ToolChoice{Mode: llm.ToolChoiceNamed, Name: name}, nil
}

func decodeRealtimeItem(data json.RawMessage) (*llm.Message, *llm.ToolResultBlock, error) {
	var wire realtimeItemWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, nil, fmt.Errorf("decode OpenAI Realtime item: %w", err)
	}
	if wire.Type == "function_call_output" {
		if wire.CallID == "" {
			return nil, nil, fmt.Errorf("decode OpenAI Realtime function_call_output: missing call_id")
		}
		return nil, &llm.ToolResultBlock{
			ToolCallID: wire.CallID,
			Content:    []llm.ContentBlock{llm.TextBlock{Text: wire.Output}},
		}, nil
	}
	if wire.Type != "message" {
		return nil, nil, nil
	}
	role := llm.Role(wire.Role)
	switch role {
	case llm.RoleSystem, llm.RoleDeveloper, llm.RoleUser, llm.RoleAssistant:
	default:
		return nil, nil, nil
	}

	message := &llm.Message{Role: role}
	for _, raw := range wire.Content {
		var part realtimeTextPartWire
		if err := json.Unmarshal(raw, &part); err != nil {
			return nil, nil, fmt.Errorf("decode OpenAI Realtime item content: %w", err)
		}
		switch part.Type {
		case "input_text", "text", "output_text":
			message.Content = append(message.Content, llm.TextBlock{Text: part.Text})
		default:
			return nil, nil, nil
		}
	}
	return message, nil, nil
}

func realtimeEventType(wireType string) llm.RealtimeEventType {
	switch wireType {
	case "session.start":
		return llm.RealtimeEventSessionStart
	case "session.update":
		return llm.RealtimeEventSessionUpdate
	case "input_audio_buffer.append", "input_audio.append":
		return llm.RealtimeEventInputAudioAppend
	case "input_audio_buffer.commit", "input_audio.commit":
		return llm.RealtimeEventInputAudioCommit
	case "input_audio_buffer.clear", "input_audio.clear":
		return llm.RealtimeEventInputAudioClear
	case "conversation.item.create", "response.item.create":
		return llm.RealtimeEventItemCreate
	case "response.create":
		return llm.RealtimeEventResponseCreate
	case "response.cancel":
		return llm.RealtimeEventResponseCancel
	default:
		return llm.RealtimeEventUnknown
	}
}

// RealtimeServerEncoder encodes the portable text/function/audio canonical
// stream into OpenAI Realtime WebSocket server events.
type RealtimeServerEncoder struct {
	sequence     uint64
	responseID   string
	model        string
	text         strings.Builder
	arguments    strings.Builder
	usage        llm.Usage
	started      bool
	contentOpen  bool
	stopped      bool
	activeKind   string
	activeIndex  int
	activeItemID string
	activeCallID string
	activeName   string
	output       []any
}

func NewRealtimeServerEncoder() *RealtimeServerEncoder { return &RealtimeServerEncoder{} }

func (e *RealtimeServerEncoder) Encode(event llm.StreamEvent) ([][]byte, error) {
	switch event.Type {
	case llm.StreamEventResponseStart:
		return e.startResponse(event)
	case llm.StreamEventContentStart, llm.StreamEventToolCallStart:
		return e.startContent(event)
	case llm.StreamEventTextDelta:
		return e.textDelta(event)
	case llm.StreamEventAudioDelta:
		return e.audioDelta(event)
	case llm.StreamEventToolCallDelta:
		return e.toolCallDelta(event)
	case llm.StreamEventUsage:
		if event.Usage != nil {
			e.usage = *event.Usage
		}
		return nil, nil
	case llm.StreamEventContentStop:
		return e.stopContent(event)
	case llm.StreamEventResponseStop:
		return e.stopResponse(event)
	default:
		return nil, fmt.Errorf("OpenAI Realtime server encoder: unsupported canonical event %q", event.Type)
	}
}

func (e *RealtimeServerEncoder) startResponse(event llm.StreamEvent) ([][]byte, error) {
	if e.started && !e.stopped {
		return nil, fmt.Errorf("OpenAI Realtime server encoder received duplicate response start")
	}
	e.reset()
	e.started = true
	e.model = event.Model
	e.responseID = event.ResponseID
	if e.responseID == "" {
		e.responseID = e.nextID("resp")
	}
	return e.marshalEvents(map[string]any{"type": "response.created", "event_id": e.nextID("event"), "response": e.responseSnapshot("in_progress", nil)})
}

func (e *RealtimeServerEncoder) startContent(event llm.StreamEvent) ([][]byte, error) {
	if !e.started || e.stopped || e.contentOpen {
		return nil, fmt.Errorf("content start outside valid OpenAI Realtime response state")
	}
	e.contentOpen = true
	e.activeIndex = event.Index
	e.activeItemID = e.nextID("item")
	outputIndex := len(e.output)

	switch block := event.Block.(type) {
	case llm.TextBlock:
		e.activeKind = "text"
		e.text.Reset()
		item := e.messageItemSnapshot("in_progress", map[string]any{"type": "text", "text": ""}, false)
		return e.marshalEvents(
			map[string]any{"type": "response.output_item.added", "event_id": e.nextID("event"), "response_id": e.responseID, "output_index": outputIndex, "item": item},
			map[string]any{"type": "response.content_part.added", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": outputIndex, "content_index": 0, "part": map[string]any{"type": "text", "text": ""}},
		)
	case llm.AudioBlock:
		if block.MediaType != "audio/pcm;rate=24000" {
			e.contentOpen = false
			return nil, fmt.Errorf("OpenAI Realtime audio bridge requires PCM 24kHz output, got %q", block.MediaType)
		}
		e.activeKind = "audio"
		part := map[string]any{"type": "audio", "transcript": ""}
		item := e.messageItemSnapshot("in_progress", part, false)
		return e.marshalEvents(
			map[string]any{"type": "response.output_item.added", "event_id": e.nextID("event"), "response_id": e.responseID, "output_index": outputIndex, "item": item},
			map[string]any{"type": "response.content_part.added", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": outputIndex, "content_index": 0, "part": part},
		)
	case llm.ToolCallBlock:
		if block.ID == "" || block.Name == "" {
			return nil, fmt.Errorf("OpenAI Realtime function call requires id and name")
		}
		e.activeKind = "tool"
		e.activeCallID = block.ID
		e.activeName = block.Name
		e.arguments.Reset()
		return e.marshalEvents(map[string]any{"type": "response.output_item.added", "event_id": e.nextID("event"), "response_id": e.responseID, "output_index": outputIndex, "item": e.toolItemSnapshot("in_progress", "")})
	default:
		e.contentOpen = false
		return nil, fmt.Errorf("OpenAI Realtime bridge cannot encode content block %T", event.Block)
	}
}

func (e *RealtimeServerEncoder) textDelta(event llm.StreamEvent) ([][]byte, error) {
	if !e.contentOpen || e.stopped || e.activeKind != "text" || event.Index != e.activeIndex {
		return nil, fmt.Errorf("text_delta outside active OpenAI Realtime text content")
	}
	e.text.WriteString(event.TextDelta)
	return e.marshalEvents(map[string]any{"type": "response.output_text.delta", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": len(e.output), "content_index": 0, "delta": event.TextDelta})
}

func (e *RealtimeServerEncoder) audioDelta(event llm.StreamEvent) ([][]byte, error) {
	if !e.contentOpen || e.stopped || e.activeKind != "audio" || event.Index != e.activeIndex {
		return nil, fmt.Errorf("audio_delta outside active OpenAI Realtime audio content")
	}
	if event.AudioMediaType != "" && event.AudioMediaType != "audio/pcm;rate=24000" {
		return nil, fmt.Errorf("OpenAI Realtime audio bridge cannot encode %q", event.AudioMediaType)
	}
	return e.marshalEvents(map[string]any{"type": "response.output_audio.delta", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": len(e.output), "content_index": 0, "delta": event.AudioDelta})
}

func (e *RealtimeServerEncoder) toolCallDelta(event llm.StreamEvent) ([][]byte, error) {
	if !e.contentOpen || e.stopped || e.activeKind != "tool" || event.Index != e.activeIndex {
		return nil, fmt.Errorf("tool_call_delta outside active OpenAI Realtime function call")
	}
	if event.ToolCallDelta == nil {
		return nil, fmt.Errorf("tool_call_delta is missing payload")
	}
	e.arguments.WriteString(event.ToolCallDelta.ArgumentsDelta)
	return e.marshalEvents(map[string]any{"type": "response.function_call_arguments.delta", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": len(e.output), "call_id": e.activeCallID, "delta": event.ToolCallDelta.ArgumentsDelta})
}

func (e *RealtimeServerEncoder) stopContent(event llm.StreamEvent) ([][]byte, error) {
	if !e.contentOpen || e.stopped || event.Index != e.activeIndex {
		return nil, fmt.Errorf("content_stop outside active OpenAI Realtime content")
	}
	e.contentOpen = false
	outputIndex := len(e.output)

	switch e.activeKind {
	case "text":
		text := e.text.String()
		part := map[string]any{"type": "text", "text": text}
		item := e.messageItemSnapshot("completed", part, true)
		e.output = append(e.output, item)
		return e.marshalEvents(
			map[string]any{"type": "response.output_text.done", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": outputIndex, "content_index": 0, "text": text},
			map[string]any{"type": "response.content_part.done", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": outputIndex, "content_index": 0, "part": part},
			map[string]any{"type": "response.output_item.done", "event_id": e.nextID("event"), "response_id": e.responseID, "output_index": outputIndex, "item": item},
		)
	case "audio":
		part := map[string]any{"type": "audio", "transcript": ""}
		item := e.messageItemSnapshot("completed", part, true)
		e.output = append(e.output, item)
		return e.marshalEvents(
			map[string]any{"type": "response.output_audio.done", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": outputIndex, "content_index": 0},
			map[string]any{"type": "response.content_part.done", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": outputIndex, "content_index": 0, "part": part},
			map[string]any{"type": "response.output_item.done", "event_id": e.nextID("event"), "response_id": e.responseID, "output_index": outputIndex, "item": item},
		)
	case "tool":
		arguments := e.arguments.String()
		if arguments == "" {
			arguments = "{}"
		}
		item := e.toolItemSnapshot("completed", arguments)
		e.output = append(e.output, item)
		return e.marshalEvents(
			map[string]any{"type": "response.function_call_arguments.done", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": outputIndex, "call_id": e.activeCallID, "name": e.activeName, "arguments": arguments},
			map[string]any{"type": "response.output_item.done", "event_id": e.nextID("event"), "response_id": e.responseID, "output_index": outputIndex, "item": item},
		)
	default:
		return nil, fmt.Errorf("unknown OpenAI Realtime content kind %q", e.activeKind)
	}
}

func (e *RealtimeServerEncoder) stopResponse(event llm.StreamEvent) ([][]byte, error) {
	if !e.started || e.stopped || e.contentOpen {
		return nil, fmt.Errorf("response_stop outside valid OpenAI Realtime response state")
	}
	switch event.StopReason {
	case llm.StopReasonEndTurn, llm.StopReasonStopSequence, llm.StopReasonToolUse:
	default:
		return nil, fmt.Errorf("OpenAI Realtime bridge cannot encode stop reason %q", event.StopReason)
	}
	e.stopped = true
	return e.marshalEvents(map[string]any{"type": "response.done", "event_id": e.nextID("event"), "response": e.responseSnapshot("completed", nil)})
}

func (e *RealtimeServerEncoder) responseSnapshot(status string, statusDetails any) map[string]any {
	usage := any(nil)
	if e.usage.InputTokens != 0 || e.usage.OutputTokens != 0 || e.usage.CacheReadTokens != 0 || e.usage.ReasoningTokens != 0 {
		usage = map[string]any{"total_tokens": e.usage.InputTokens + e.usage.OutputTokens, "input_tokens": e.usage.InputTokens, "output_tokens": e.usage.OutputTokens, "input_token_details": map[string]any{"text_tokens": e.usage.InputTokens, "audio_tokens": 0, "image_tokens": 0, "cached_tokens": e.usage.CacheReadTokens}, "output_token_details": map[string]any{"text_tokens": e.usage.OutputTokens, "audio_tokens": 0}}
	}
	modality := "text"
	if e.activeKind == "audio" {
		modality = "audio"
	}
	return map[string]any{"object": "realtime.response", "id": e.responseID, "status": status, "status_details": statusDetails, "output": append([]any(nil), e.output...), "conversation_id": nil, "output_modalities": []string{modality}, "max_output_tokens": "inf", "usage": usage, "metadata": nil}
}

func (e *RealtimeServerEncoder) messageItemSnapshot(status string, part map[string]any, completed bool) map[string]any {
	content := []any{}
	if completed {
		content = append(content, part)
	}
	return map[string]any{"id": e.activeItemID, "object": "realtime.item", "type": "message", "status": status, "role": "assistant", "content": content}
}

func (e *RealtimeServerEncoder) toolItemSnapshot(status, arguments string) map[string]any {
	return map[string]any{"id": e.activeItemID, "object": "realtime.item", "type": "function_call", "status": status, "call_id": e.activeCallID, "name": e.activeName, "arguments": arguments}
}

func (e *RealtimeServerEncoder) marshalEvents(events ...map[string]any) ([][]byte, error) {
	encoded := make([][]byte, 0, len(events))
	for _, event := range events {
		data, err := json.Marshal(event)
		if err != nil {
			return nil, fmt.Errorf("encode OpenAI Realtime server event: %w", err)
		}
		encoded = append(encoded, data)
	}
	return encoded, nil
}

func (e *RealtimeServerEncoder) nextID(prefix string) string {
	e.sequence++
	return fmt.Sprintf("%s_gateway_%d", prefix, e.sequence)
}

func (e *RealtimeServerEncoder) reset() {
	e.responseID = ""
	e.model = ""
	e.text.Reset()
	e.arguments.Reset()
	e.usage = llm.Usage{}
	e.contentOpen = false
	e.stopped = false
	e.activeKind = ""
	e.activeIndex = 0
	e.activeItemID = ""
	e.activeCallID = ""
	e.activeName = ""
	e.output = nil
}

func EncodeRealtimeSessionCreated(model string) ([]byte, error) {
	return json.Marshal(map[string]any{
		"type":     "session.created",
		"event_id": "event_gateway_session_created",
		"session": map[string]any{
			"type":              "realtime",
			"object":            "realtime.session",
			"id":                "sess_gateway",
			"model":             model,
			"output_modalities": []string{"text"},
			"instructions":      "",
			"tools":             []any{},
			"tool_choice":       "auto",
			"max_output_tokens": "inf",
			"tracing":           nil,
			"truncation":        "auto",
			"prompt":            nil,
			"audio":             nil,
			"include":           nil,
		},
	})
}

func EncodeRealtimeError(code, message string) ([]byte, error) {
	if code == "" {
		code = "translation_error"
	}
	if message == "" {
		message = "realtime translation failed"
	}
	data, err := json.Marshal(map[string]any{
		"type":     "error",
		"event_id": "event_gateway_error",
		"error": map[string]any{
			"type":     code,
			"code":     code,
			"message":  message,
			"param":    nil,
			"event_id": nil,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("encode OpenAI Realtime error: %w", err)
	}
	return data, nil
}

func EncodeBackgroundResponseState(state dto.BackgroundResponseState) ([]byte, error) {
	if state.CreatedAt == 0 {
		state.CreatedAt = time.Now().Unix()
	}
	var conversation any
	if state.ConversationID != "" {
		conversation = responseConversation{ID: state.ConversationID}
	}
	var responseError any
	if state.ErrorMessage != "" {
		responseError = map[string]any{
			"code":    "background_error",
			"message": state.ErrorMessage,
		}
	}
	return json.Marshal(map[string]any{
		"id":                   NormalizeResponsesID(state.ID),
		"object":               "response",
		"created_at":           state.CreatedAt,
		"status":               state.Status,
		"error":                responseError,
		"incomplete_details":   nil,
		"model":                state.Model,
		"output":               []any{},
		"parallel_tool_calls":  true,
		"previous_response_id": nullableString(state.PreviousResponseID),
		"conversation":         conversation,
		"background":           true,
		"store":                state.Store,
		"usage":                nil,
		"metadata":             map[string]string{},
	})
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func DecodeResponsesRequest(data []byte) (llm.Request, error) {
	var wire responsesRequest
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Request{}, fmt.Errorf("decode OpenAI Responses request: %w", err)
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return llm.Request{}, fmt.Errorf("decode OpenAI Responses metadata: %w", err)
	}
	rawTools := CloneRaw(raw["tools"])
	for _, key := range []string{
		"model", "instructions", "input", "tools", "tool_choice",
		"parallel_tool_calls", "max_output_tokens", "temperature", "top_p", "reasoning", "text",
		"previous_response_id", "conversation", "store", "background",
	} {
		delete(raw, key)
	}

	request := llm.Request{
		Model:           wire.Model,
		MaxOutputTokens: wire.MaxOutputTokens,
		Temperature:     wire.Temperature,
		TopP:            wire.TopP,
		Metadata:        raw,
	}
	state, err := decodeResponsesState(wire)
	if err != nil {
		return llm.Request{}, err
	}
	request.ResponseState = state
	if wire.Reasoning != nil {
		request.Reasoning = decodeResponsesReasoning(*wire.Reasoning)
	}
	if RawNonNull(wire.Text) {
		format, extras, err := decodeResponsesTextConfig(wire.Text)
		if err != nil {
			return llm.Request{}, err
		}
		request.ResponseFormat = format
		if len(extras) != 0 {
			if request.Metadata == nil {
				request.Metadata = make(map[string]json.RawMessage)
			}
			request.Metadata["openai.responses.text"] = extras
		}
	}

	if RawNonNull(wire.Instructions) {
		var instructions string
		if err := json.Unmarshal(wire.Instructions, &instructions); err != nil {
			return llm.Request{}, fmt.Errorf("Responses instructions must be a string: %w", err)
		}
		if instructions != "" {
			request.Messages = append(request.Messages, llm.Message{
				Role:    llm.RoleDeveloper,
				Content: []llm.ContentBlock{llm.TextBlock{Text: instructions}},
			})
			if request.ResponseState == nil {
				request.ResponseState = &llm.ResponseState{}
			}
			request.ResponseState.InstructionMessages = 1
		}
	}

	messages, err := decodeResponsesInput(wire.Input)
	if err != nil {
		return llm.Request{}, err
	}
	request.Messages = append(request.Messages, messages...)

	var rawToolObjects []map[string]json.RawMessage
	if RawNonNull(rawTools) {
		if err := json.Unmarshal(rawTools, &rawToolObjects); err != nil {
			return llm.Request{}, fmt.Errorf("decode Responses tool metadata: %w", err)
		}
	}
	for i, tool := range wire.Tools {
		switch tool.Type {
		case "function":
			if tool.Name == "" || len(tool.Parameters) == 0 {
				return llm.Request{}, fmt.Errorf("Responses function tool %d is missing name or parameters", i)
			}
			canonical := llm.Tool{
				Kind:        llm.ToolKindFunction,
				Name:        tool.Name,
				Description: tool.Description,
				InputSchema: CloneRaw(tool.Parameters),
			}
			if tool.Strict {
				canonical.Metadata = map[string]json.RawMessage{"openai.strict": json.RawMessage("true")}
			}
			request.Tools = append(request.Tools, canonical)
		case "web_search":
			if i >= len(rawToolObjects) {
				return llm.Request{}, fmt.Errorf("Responses web_search tool %d metadata is missing", i)
			}
			if extras := responseToolExtras(rawToolObjects[i], "type"); len(extras) != 0 {
				return llm.Request{}, fmt.Errorf("Responses web_search tool %d has unsupported options: %s", i, strings.Join(extras, ", "))
			}
			request.Tools = append(request.Tools, llm.Tool{Kind: llm.ToolKindWebSearch})
		default:
			return llm.Request{}, fmt.Errorf("Responses tool %d has unsupported type %q", i, tool.Type)
		}
	}

	if RawNonNull(wire.ToolChoice) {
		choice, err := decodeResponsesToolChoice(wire.ToolChoice)
		if err != nil {
			return llm.Request{}, err
		}
		request.ToolChoice = choice
	}
	if wire.ParallelToolCalls != nil && !*wire.ParallelToolCalls {
		if request.ToolChoice == nil {
			request.ToolChoice = &llm.ToolChoice{Mode: llm.ToolChoiceAuto}
		}
		request.ToolChoice.DisableParallel = true
	}

	if err := request.Validate(); err != nil {
		return llm.Request{}, fmt.Errorf("validate OpenAI Responses request: %w", err)
	}
	return request, nil
}

func decodeResponsesReasoning(wire responseReasoningConfig) *llm.ReasoningConfig {
	summary := wire.Summary
	if summary == "" {
		summary = wire.GenerateSummary
	}
	reasoning := &llm.ReasoningConfig{
		Enabled: wire.Effort != "none",
		Effort:  wire.Effort,
		Summary: summary,
	}
	if wire.Context != "" || wire.Mode != "" {
		reasoning.Metadata = make(map[string]json.RawMessage, 2)
		if wire.Context != "" {
			reasoning.Metadata["openai.context"], _ = json.Marshal(wire.Context)
		}
		if wire.Mode != "" {
			reasoning.Metadata["openai.mode"], _ = json.Marshal(wire.Mode)
		}
	}
	return reasoning
}

func ResponsesRequestStreams(data []byte) (bool, error) {
	stream, err := StreamFlag(data)
	if err != nil {
		return false, fmt.Errorf("decode Responses stream flag: %w", err)
	}
	return stream, nil
}

func decodeResponsesInput(raw json.RawMessage) ([]llm.Message, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, err
		}
		return []llm.Message{{
			Role:    llm.RoleUser,
			Content: []llm.ContentBlock{llm.TextBlock{Text: text}},
		}}, nil
	}
	if trimmed[0] != '[' {
		return nil, fmt.Errorf("Responses input must be a string or item array")
	}

	var items []responseInputItem
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, fmt.Errorf("decode Responses input items: %w", err)
	}
	messages := make([]llm.Message, 0, len(items))
	for i, item := range items {
		decoded, err := decodeResponseInputItem(item)
		if err != nil {
			return nil, fmt.Errorf("Responses input item %d: %w", i, err)
		}
		messages = append(messages, decoded...)
	}
	return messages, nil
}

func decodeResponseInputItem(item responseInputItem) ([]llm.Message, error) {
	switch item.Type {
	case "", "message":
		role, err := decodeResponsesRole(item.Role)
		if err != nil {
			return nil, err
		}
		content, err := decodeResponsesContent(item.Content)
		if err != nil {
			return nil, err
		}
		return []llm.Message{{Role: role, Content: content}}, nil

	case "function_call":
		arguments := json.RawMessage(item.Arguments)
		if len(arguments) == 0 {
			arguments = json.RawMessage(`{}`)
		}
		if !json.Valid(arguments) {
			return nil, fmt.Errorf("function_call arguments are not valid JSON")
		}
		return []llm.Message{{
			Role: llm.RoleAssistant,
			Content: []llm.ContentBlock{llm.ToolCallBlock{
				ID:        item.CallID,
				Name:      item.Name,
				Arguments: CloneRaw(arguments),
			}},
		}}, nil

	case "function_call_output":
		content, err := decodeFunctionCallOutput(item.Output)
		if err != nil {
			return nil, err
		}
		return []llm.Message{{
			Role: llm.RoleUser,
			Content: []llm.ContentBlock{llm.ToolResultBlock{
				ToolCallID: item.CallID,
				Content:    content,
			}},
		}}, nil

	default:
		return nil, fmt.Errorf("unsupported Responses input item type %q", item.Type)
	}
}

func decodeResponsesContent(raw json.RawMessage) ([]llm.ContentBlock, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, err
		}
		return []llm.ContentBlock{llm.TextBlock{Text: text}}, nil
	}

	var parts []responseContentPart
	if err := json.Unmarshal(trimmed, &parts); err != nil {
		return nil, fmt.Errorf("decode Responses message content: %w", err)
	}
	blocks := make([]llm.ContentBlock, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case "input_text", "output_text":
			blocks = append(blocks, llm.TextBlock{Text: part.Text})
		case "input_image":
			if part.FileID != "" {
				blocks = append(blocks, llm.ImageBlock{Source: llm.MediaSource{Type: llm.MediaSourceFile, FileID: part.FileID}})
				continue
			}
			if part.ImageURL == "" {
				return nil, fmt.Errorf("input_image requires image_url or file_id")
			}
			blocks = append(blocks, llm.ImageBlock{Source: decodeImageURL(part.ImageURL)})
		case "input_file":
			switch {
			case part.FileData != "":
				mediaType, data, ok := parseDataURL(part.FileData)
				if !ok {
					return nil, fmt.Errorf("input_file file_data must be a base64 data URL")
				}
				if _, err := base64.StdEncoding.DecodeString(data); err != nil {
					return nil, fmt.Errorf("input_file file_data contains invalid base64: %w", err)
				}
				blocks = append(blocks, llm.DocumentBlock{
					Source: llm.MediaSource{Type: llm.MediaSourceBase64, MediaType: mediaType, Data: data},
					Name:   part.Filename,
				})
			case part.FileID != "":
				blocks = append(blocks, llm.DocumentBlock{Source: llm.MediaSource{Type: llm.MediaSourceFile, FileID: part.FileID}, Name: part.Filename})
			case part.FileURL != "":
				blocks = append(blocks, llm.DocumentBlock{Source: llm.MediaSource{Type: llm.MediaSourceURL, URL: part.FileURL}, Name: part.Filename})
			default:
				return nil, fmt.Errorf("input_file requires file_data, file_id, or file_url")
			}
		default:
			return nil, fmt.Errorf("unsupported Responses content part %q", part.Type)
		}
	}
	return blocks, nil
}

func decodeFunctionCallOutput(raw json.RawMessage) ([]llm.ContentBlock, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return []llm.ContentBlock{llm.TextBlock{}}, nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, err
		}
		return []llm.ContentBlock{llm.TextBlock{Text: text}}, nil
	}
	return decodeResponsesContent(trimmed)
}

var responsesRoles = map[string]llm.Role{
	"system":    llm.RoleSystem,
	"developer": llm.RoleDeveloper,
	"user":      llm.RoleUser,
	"assistant": llm.RoleAssistant,
}

func decodeResponsesRole(role string) (llm.Role, error) {
	return DecodeRole(role, "Responses message", responsesRoles)
}

func decodeResponsesToolChoice(raw json.RawMessage) (*llm.ToolChoice, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var value string
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return nil, err
		}
		switch value {
		case "auto":
			return &llm.ToolChoice{Mode: llm.ToolChoiceAuto}, nil
		case "required":
			return &llm.ToolChoice{Mode: llm.ToolChoiceRequired}, nil
		case "none":
			return &llm.ToolChoice{Mode: llm.ToolChoiceNone}, nil
		default:
			return nil, fmt.Errorf("unsupported Responses tool_choice %q", value)
		}
	}

	var choice struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(trimmed, &choice); err != nil {
		return nil, fmt.Errorf("decode Responses tool_choice: %w", err)
	}
	if choice.Type != "function" || choice.Name == "" {
		return nil, fmt.Errorf("unsupported Responses tool_choice type %q", choice.Type)
	}
	return &llm.ToolChoice{Mode: llm.ToolChoiceNamed, Name: choice.Name}, nil
}

func responseToolExtras(object map[string]json.RawMessage, known ...string) []string {
	if len(object) == 0 {
		return nil
	}
	// Fast path for the only hot call site (known == ["type"]): skip the
	// per-tool map allocation and compare directly.
	if len(known) == 1 {
		single := known[0]
		extras := make([]string, 0, len(object))
		for key := range object {
			if key != single {
				extras = append(extras, key)
			}
		}
		sort.Strings(extras)
		if len(extras) == 0 {
			return nil
		}
		return extras
	}
	allowed := make(map[string]struct{}, len(known))
	for _, key := range known {
		allowed[key] = struct{}{}
	}
	extras := make([]string, 0, len(object))
	for key := range object {
		if _, ok := allowed[key]; !ok {
			extras = append(extras, key)
		}
	}
	sort.Strings(extras)
	if len(extras) == 0 {
		return nil
	}
	return extras
}

func decodeResponsesState(wire responsesRequest) (*llm.ResponseState, error) {
	state := &llm.ResponseState{PreviousResponseID: wire.PreviousResponseID, Store: true}
	if wire.Store != nil {
		state.Store = *wire.Store
	}
	if wire.Background != nil {
		state.Background = *wire.Background
	}
	if RawNonNull(wire.Conversation) {
		var id string
		if err := json.Unmarshal(wire.Conversation, &id); err != nil {
			var object struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(wire.Conversation, &object); err != nil || object.ID == "" {
				return nil, fmt.Errorf("Responses conversation must be a string or object with id")
			}
			id = object.ID
		}
		state.ConversationID = id
	}
	if state.PreviousResponseID != "" && state.ConversationID != "" {
		return nil, fmt.Errorf("Responses previous_response_id cannot be used with conversation")
	}
	if state.Background && wire.Stream {
		return nil, fmt.Errorf("Responses background mode cannot be combined with stream=true")
	}
	if state.Background && !state.Store {
		return nil, fmt.Errorf("Responses background mode requires store=true")
	}
	return state, nil
}

func EncodeResponsesResponse(response llm.Response) ([]byte, error) {
	status := "completed"
	var incomplete any
	switch response.StopReason {
	case llm.StopReasonEndTurn, llm.StopReasonStopSequence, llm.StopReasonToolUse, llm.StopReasonContentBlock:
	case llm.StopReasonMaxTokens:
		status = "incomplete"
		incomplete = map[string]string{"reason": "max_output_tokens"}
	default:
		return nil, fmt.Errorf("unsupported canonical stop reason %q for Responses", response.StopReason)
	}

	output, outputText, err := encodeResponsesOutput(response)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	if response.CreatedAt != 0 {
		now = response.CreatedAt
	}
	response.ID = NormalizeResponsesID(response.ID)
	var conversation *responseConversation
	if response.ConversationID != "" {
		conversation = &responseConversation{ID: response.ConversationID}
	}
	wire := responseObject{
		ID:                 response.ID,
		Object:             "response",
		CreatedAt:          now,
		Status:             status,
		Error:              nil,
		IncompleteDetails:  incomplete,
		Model:              response.Model,
		PreviousResponseID: response.PreviousResponseID,
		Conversation:       conversation,
		Background:         response.Background,
		Store:              response.Store,
		Output:             output,
		OutputText:         outputText,
		Usage:              encodeResponsesUsage(response.Usage),
	}
	if status == "completed" {
		wire.CompletedAt = now
	}

	encoded, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode OpenAI Responses response: %w", err)
	}
	return encoded, nil
}

func encodeResponsesUsage(usage llm.Usage) responseUsage {
	return responseUsage{
		InputTokens: usage.InputTokens,
		InputTokensDetails: responseInputTokenDetails{
			CachedTokens:     usage.CacheReadTokens,
			CacheWriteTokens: usage.CacheWriteTokens,
		},
		OutputTokens: usage.OutputTokens,
		OutputTokensDetail: responseOutputTokenDetails{
			ReasoningTokens: usage.ReasoningTokens,
		},
		TotalTokens: usage.InputTokens + usage.OutputTokens,
	}
}

func encodeResponsesOutput(response llm.Response) ([]responseOutputItem, string, error) {
	items := make([]responseOutputItem, 0, len(response.Content))
	var allText []string
	var textParts []responseOutputPart
	messageIndex := 0
	callIndex := 0
	searchIndex := 0
	reasoningIndex := 0
	isRefusal := response.StopReason == llm.StopReasonContentBlock

	flushText := func() {
		if len(textParts) == 0 {
			return
		}
		items = append(items, responseOutputItem{
			ID:      fmt.Sprintf("msg_gateway_%d", messageIndex),
			Type:    "message",
			Status:  "completed",
			Role:    "assistant",
			Content: append([]responseOutputPart(nil), textParts...),
		})
		messageIndex++
		textParts = textParts[:0]
	}

	for _, block := range response.Content {
		switch value := block.(type) {
		case llm.TextBlock:
			if isRefusal {
				textParts = append(textParts, responseOutputPart{
					Type:    "refusal",
					Refusal: value.Text,
				})
				continue
			}
			annotations := make([]any, 0, len(value.Citations))
			for _, citation := range value.Citations {
				annotations = append(annotations, responseURLCitation{
					Type:       "url_citation",
					StartIndex: citation.StartIndex,
					EndIndex:   citation.EndIndex,
					URL:        citation.URL,
					Title:      citation.Title,
				})
			}
			textParts = append(textParts, responseOutputPart{
				Type:        "output_text",
				Text:        value.Text,
				Annotations: annotations,
			})
			allText = append(allText, value.Text)

		case llm.WebSearchCallBlock:
			flushText()
			items = append(items, responseOutputItem{
				ID:     fmt.Sprintf("ws_gateway_%d", searchIndex),
				Type:   "web_search_call",
				Status: "completed",
				Action: &responseWebSearchAction{
					Type:    "search",
					Queries: append([]string(nil), value.Queries...),
				},
			})
			searchIndex++

		case llm.ToolCallBlock:
			flushText()
			items = append(items, responseOutputItem{
				ID:        fmt.Sprintf("fc_gateway_%d", callIndex),
				Type:      "function_call",
				Status:    "completed",
				CallID:    value.ID,
				Name:      value.Name,
				Arguments: string(value.Arguments),
			})
			callIndex++

		case llm.ReasoningBlock:
			flushText()
			if value.Text == "" {
				continue
			}
			items = append(items, responseOutputItem{
				ID:     fmt.Sprintf("rs_gateway_%d", reasoningIndex),
				Type:   "reasoning",
				Status: "completed",
				Summary: []responseSummaryPart{{
					Type: "summary_text",
					Text: value.Text,
				}},
			})
			reasoningIndex++

		default:
			return nil, "", fmt.Errorf("canonical response block %T cannot be represented in Responses output", block)
		}
	}
	flushText()
	return items, strings.Join(allText, ""), nil
}

func decodeResponsesTextConfig(raw json.RawMessage) (*llm.ResponseFormat, json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return nil, nil, fmt.Errorf("decode Responses text config: %w", err)
	}

	var responseFormat *llm.ResponseFormat
	if formatRaw, ok := object["format"]; ok {
		delete(object, "format")
		var format struct {
			Type        string          `json:"type"`
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Schema      json.RawMessage `json:"schema"`
			Strict      bool            `json:"strict"`
		}
		if err := json.Unmarshal(formatRaw, &format); err != nil {
			return nil, nil, fmt.Errorf("decode Responses text.format: %w", err)
		}
		switch format.Type {
		case "", "text":
		case "json_schema":
			responseFormat = &llm.ResponseFormat{
				Name:        format.Name,
				Description: format.Description,
				JSONSchema:  CloneRaw(format.Schema),
				Strict:      format.Strict,
			}
		default:
			object["format"] = CloneRaw(formatRaw)
		}
	}
	if len(object) == 0 {
		return responseFormat, nil, nil
	}
	extras, err := json.Marshal(object)
	if err != nil {
		return nil, nil, err
	}
	return responseFormat, extras, nil
}

type responsesStreamBlock struct {
	kind        string
	outputIndex int
	itemID      string
	callID      string
	name        string
	text        strings.Builder
	arguments   strings.Builder
}

type ResponsesStreamEncoder struct {
	w                  io.Writer
	includeObfuscation bool
	id                 string
	model              string
	createdAt          int64
	sequence           int64
	started            bool
	stopped            bool
	latestUsage        llm.Usage
	output             []responseOutputItem
	blocks             map[int]*responsesStreamBlock
	allText            strings.Builder
	refusalMode        bool
	previousResponseID string
	conversationID     string
	store              bool
}

func NewResponsesStreamEncoder(w io.Writer, includeObfuscation bool) *ResponsesStreamEncoder {
	return &ResponsesStreamEncoder{
		w:                  w,
		includeObfuscation: includeObfuscation,
		blocks:             make(map[int]*responsesStreamBlock),
	}
}

func (e *ResponsesStreamEncoder) SetRefusalMode(enabled bool) {
	e.refusalMode = enabled
}

func (e *ResponsesStreamEncoder) SetState(previousResponseID, conversationID string, store bool) {
	e.previousResponseID = previousResponseID
	e.conversationID = conversationID
	e.store = store
}

func (e *ResponsesStreamEncoder) Encode(event llm.StreamEvent) error {
	switch event.Type {
	case llm.StreamEventResponseStart:
		return e.startResponse(event)
	case llm.StreamEventContentStart:
		return e.startContent(event)
	case llm.StreamEventTextDelta:
		return e.writeTextDelta(event)
	case llm.StreamEventToolCallStart:
		return e.startToolCall(event)
	case llm.StreamEventToolCallDelta:
		return e.writeToolCallDelta(event)
	case llm.StreamEventContentStop:
		return e.stopContent(event)
	case llm.StreamEventUsage:
		if event.Usage != nil {
			e.latestUsage = *event.Usage
		}
		return nil
	case llm.StreamEventResponseStop:
		return e.stopResponse(event)
	case llm.StreamEventReasoningDelta:
		return e.writeReasoningDelta(event)
	case llm.StreamEventError:
		return e.failResponse(event)
	default:
		return fmt.Errorf("unsupported canonical stream event %q", event.Type)
	}
}

func (e *ResponsesStreamEncoder) startResponse(event llm.StreamEvent) error {
	if e.started {
		return fmt.Errorf("Responses stream received duplicate response start")
	}
	e.started = true
	e.id = NormalizeResponsesID(event.ResponseID)
	e.model = event.Model
	e.createdAt = time.Now().Unix()

	if err := e.write("response.created", map[string]any{
		"response": e.snapshot("in_progress", nil, false),
	}); err != nil {
		return err
	}
	return e.write("response.in_progress", map[string]any{
		"response": e.snapshot("in_progress", nil, false),
	})
}

func (e *ResponsesStreamEncoder) startContent(event llm.StreamEvent) error {
	if !e.started || e.stopped {
		return fmt.Errorf("content_start outside active Responses stream")
	}
	if _, exists := e.blocks[event.Index]; exists {
		return fmt.Errorf("content block %d already started", event.Index)
	}

	switch block := event.Block.(type) {
	case llm.ReasoningBlock:
		return e.startReasoningContent(event, block)
	case llm.TextBlock:
		state := &responsesStreamBlock{
			kind:        "text",
			outputIndex: len(e.output),
			itemID:      fmt.Sprintf("msg_gateway_%d", len(e.output)),
		}
		e.blocks[event.Index] = state
		item := responseOutputItem{
			ID:      state.itemID,
			Type:    "message",
			Status:  "in_progress",
			Role:    "assistant",
			Content: []responseOutputPart{},
		}
		e.output = append(e.output, item)
		if err := e.write("response.output_item.added", map[string]any{
			"output_index": state.outputIndex,
			"item":         item,
		}); err != nil {
			return err
		}
		part := responseOutputPart{Type: "output_text", Text: block.Text, Annotations: []any{}}
		if e.refusalMode {
			part = responseOutputPart{Type: "refusal", Refusal: block.Text}
		}
		if err := e.write("response.content_part.added", map[string]any{
			"item_id":       state.itemID,
			"output_index":  state.outputIndex,
			"content_index": 0,
			"part":          part,
		}); err != nil {
			return err
		}
		if block.Text != "" {
			state.text.WriteString(block.Text)
			if e.refusalMode {
				return e.writeRefusalDelta(state, block.Text)
			}
			e.allText.WriteString(block.Text)
			return e.writeOutputTextDelta(state, block.Text)
		}
		return nil
	default:
		return fmt.Errorf("content_start block %T is not supported by Responses stream encoder", event.Block)
	}
}

func (e *ResponsesStreamEncoder) writeTextDelta(event llm.StreamEvent) error {
	state, ok := e.blocks[event.Index]
	if !ok || state.kind != "text" {
		return fmt.Errorf("text_delta for unopened text block %d", event.Index)
	}
	state.text.WriteString(event.TextDelta)
	if e.refusalMode {
		return e.writeRefusalDelta(state, event.TextDelta)
	}
	e.allText.WriteString(event.TextDelta)
	return e.writeOutputTextDelta(state, event.TextDelta)
}

func (e *ResponsesStreamEncoder) startToolCall(event llm.StreamEvent) error {
	if !e.started || e.stopped {
		return fmt.Errorf("tool_call_start outside active Responses stream")
	}
	if _, exists := e.blocks[event.Index]; exists {
		return fmt.Errorf("content block %d already started", event.Index)
	}
	block, ok := event.Block.(llm.ToolCallBlock)
	if !ok {
		return fmt.Errorf("tool_call_start block is %T", event.Block)
	}
	state := &responsesStreamBlock{
		kind:        "tool",
		outputIndex: len(e.output),
		itemID:      fmt.Sprintf("fc_gateway_%d", len(e.output)),
		callID:      block.ID,
		name:        block.Name,
	}
	e.blocks[event.Index] = state
	item := responseOutputItem{
		ID:        state.itemID,
		Type:      "function_call",
		Status:    "in_progress",
		CallID:    state.callID,
		Name:      state.name,
		Arguments: "",
	}
	e.output = append(e.output, item)
	return e.write("response.output_item.added", map[string]any{
		"output_index": state.outputIndex,
		"item":         item,
	})
}

func (e *ResponsesStreamEncoder) writeToolCallDelta(event llm.StreamEvent) error {
	state, ok := e.blocks[event.Index]
	if !ok || state.kind != "tool" {
		return fmt.Errorf("tool_call_delta for unopened tool block %d", event.Index)
	}
	if event.ToolCallDelta == nil {
		return fmt.Errorf("tool_call_delta is missing delta payload")
	}
	if event.ToolCallDelta.ArgumentsDelta == "" {
		return nil
	}
	state.arguments.WriteString(event.ToolCallDelta.ArgumentsDelta)
	fields := map[string]any{
		"item_id":      state.itemID,
		"output_index": state.outputIndex,
		"delta":        event.ToolCallDelta.ArgumentsDelta,
	}
	e.addObfuscation(fields)
	return e.write("response.function_call_arguments.delta", fields)
}

func (e *ResponsesStreamEncoder) stopContent(event llm.StreamEvent) error {
	state, ok := e.blocks[event.Index]
	if !ok {
		return fmt.Errorf("content_stop for unopened block %d", event.Index)
	}
	delete(e.blocks, event.Index)

	switch state.kind {
	case "reasoning":
		return e.stopReasoningContent(state)
	case "text":
		text := state.text.String()
		if e.refusalMode {
			if err := e.write("response.refusal.done", map[string]any{
				"item_id":       state.itemID,
				"output_index":  state.outputIndex,
				"content_index": 0,
				"refusal":       text,
			}); err != nil {
				return err
			}
			part := responseOutputPart{Type: "refusal", Refusal: text}
			if err := e.write("response.content_part.done", map[string]any{
				"item_id":       state.itemID,
				"output_index":  state.outputIndex,
				"content_index": 0,
				"part":          part,
			}); err != nil {
				return err
			}
			e.output[state.outputIndex].Status = "completed"
			e.output[state.outputIndex].Content = []responseOutputPart{part}
			return e.write("response.output_item.done", map[string]any{
				"output_index": state.outputIndex,
				"item":         e.output[state.outputIndex],
			})
		}
		if err := e.write("response.output_text.done", map[string]any{
			"item_id":       state.itemID,
			"output_index":  state.outputIndex,
			"content_index": 0,
			"text":          text,
		}); err != nil {
			return err
		}
		part := responseOutputPart{Type: "output_text", Text: text, Annotations: []any{}}
		if err := e.write("response.content_part.done", map[string]any{
			"item_id":       state.itemID,
			"output_index":  state.outputIndex,
			"content_index": 0,
			"part":          part,
		}); err != nil {
			return err
		}
		e.output[state.outputIndex].Status = "completed"
		e.output[state.outputIndex].Content = []responseOutputPart{part}
		return e.write("response.output_item.done", map[string]any{
			"output_index": state.outputIndex,
			"item":         e.output[state.outputIndex],
		})

	case "tool":
		arguments := state.arguments.String()
		if arguments == "" {
			arguments = "{}"
		}
		if err := e.write("response.function_call_arguments.done", map[string]any{
			"item_id":      state.itemID,
			"output_index": state.outputIndex,
			"arguments":    arguments,
			"name":         state.name,
		}); err != nil {
			return err
		}
		e.output[state.outputIndex].Status = "completed"
		e.output[state.outputIndex].Arguments = arguments
		return e.write("response.output_item.done", map[string]any{
			"output_index": state.outputIndex,
			"item":         e.output[state.outputIndex],
		})
	default:
		return fmt.Errorf("unknown Responses stream block kind %q", state.kind)
	}
}

func (e *ResponsesStreamEncoder) stopResponse(event llm.StreamEvent) error {
	if !e.started || e.stopped {
		return fmt.Errorf("response_stop outside active Responses stream")
	}
	if len(e.blocks) != 0 {
		return fmt.Errorf("Responses stream stopped with %d open content blocks", len(e.blocks))
	}
	e.stopped = true

	switch event.StopReason {
	case llm.StopReasonEndTurn, llm.StopReasonStopSequence, llm.StopReasonToolUse:
		return e.write("response.completed", map[string]any{
			"response": e.snapshot("completed", nil, true),
		})
	case llm.StopReasonContentBlock:
		if !e.refusalMode {
			return fmt.Errorf("content-block stop requires refusal mode")
		}
		return e.write("response.completed", map[string]any{
			"response": e.snapshot("completed", nil, true),
		})
	case llm.StopReasonMaxTokens:
		return e.write("response.incomplete", map[string]any{
			"response": e.snapshot("incomplete", map[string]string{"reason": "max_output_tokens"}, false),
		})
	default:
		return fmt.Errorf("unsupported canonical stop reason %q for Responses stream", event.StopReason)
	}
}

func (e *ResponsesStreamEncoder) writeRefusalDelta(state *responsesStreamBlock, delta string) error {
	fields := map[string]any{
		"item_id":       state.itemID,
		"output_index":  state.outputIndex,
		"content_index": 0,
		"delta":         delta,
	}
	e.addObfuscation(fields)
	return e.write("response.refusal.delta", fields)
}

func (e *ResponsesStreamEncoder) writeOutputTextDelta(state *responsesStreamBlock, delta string) error {
	fields := map[string]any{
		"item_id":       state.itemID,
		"output_index":  state.outputIndex,
		"content_index": 0,
		"delta":         delta,
		"logprobs":      []any{},
	}
	e.addObfuscation(fields)
	return e.write("response.output_text.delta", fields)
}

func (e *ResponsesStreamEncoder) write(eventType string, fields map[string]any) error {
	fields["type"] = eventType
	fields["sequence_number"] = e.sequence
	e.sequence++
	return WriteJSON(e.w, eventType, fields)
}

func (e *ResponsesStreamEncoder) snapshot(status string, incomplete any, completed bool) responsesStreamSnapshot {
	var completedAt *int64
	if completed {
		now := time.Now().Unix()
		completedAt = &now
	}
	usage := encodeResponsesUsage(e.latestUsage)
	var previousResponseID any
	if e.previousResponseID != "" {
		previousResponseID = e.previousResponseID
	}
	var conversation *responseConversation
	if e.conversationID != "" {
		conversation = &responseConversation{ID: e.conversationID}
	}
	return responsesStreamSnapshot{
		ID:                 e.id,
		Object:             "response",
		CreatedAt:          e.createdAt,
		CompletedAt:        completedAt,
		Status:             status,
		Error:              nil,
		IncompleteDetails:  incomplete,
		Model:              e.model,
		Output:             append([]responseOutputItem(nil), e.output...),
		OutputText:         e.allText.String(),
		Usage:              &usage,
		ParallelToolCalls:  true,
		PreviousResponseID: previousResponseID,
		Conversation:       conversation,
		Reasoning:          map[string]any{"effort": nil, "summary": nil},
		Store:              e.store,
		Temperature:        1,
		Text:               map[string]any{"format": map[string]any{"type": "text"}},
		ToolChoice:         "auto",
		Tools:              []any{},
		TopP:               1,
		Truncation:         "disabled",
		Metadata:           map[string]string{},
	}
}

func (e *ResponsesStreamEncoder) addObfuscation(fields map[string]any) {
	if !e.includeObfuscation {
		return
	}
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return
	}
	fields["obfuscation"] = base64.RawURLEncoding.EncodeToString(raw[:])
}

func NormalizeResponsesID(upstreamID string) string {
	if strings.HasPrefix(upstreamID, "resp_") {
		return upstreamID
	}
	if upstreamID == "" {
		return "resp_gateway"
	}
	return "resp_" + upstreamID
}

func (e *ResponsesStreamEncoder) failResponse(event llm.StreamEvent) error {
	if !e.started || e.stopped {
		return fmt.Errorf("stream error outside active Responses stream")
	}
	if event.Error == nil {
		return fmt.Errorf("stream error is missing error payload")
	}

	e.stopped = true
	code := event.Error.Code
	if code == "" {
		code = "server_error"
	}
	snapshot := e.snapshot("failed", nil, false)
	snapshot.Error = map[string]any{
		"code":    code,
		"message": event.Error.Message,
	}
	return e.write("response.failed", map[string]any{
		"response": snapshot,
	})
}

type responsesStreamSnapshot struct {
	ID                 string                `json:"id"`
	Object             string                `json:"object"`
	CreatedAt          int64                 `json:"created_at"`
	CompletedAt        *int64                `json:"completed_at"`
	Status             string                `json:"status"`
	Error              any                   `json:"error"`
	IncompleteDetails  any                   `json:"incomplete_details"`
	Instructions       any                   `json:"instructions"`
	MaxOutputTokens    any                   `json:"max_output_tokens"`
	Model              string                `json:"model"`
	Output             []responseOutputItem  `json:"output"`
	OutputText         string                `json:"output_text,omitempty"`
	ParallelToolCalls  bool                  `json:"parallel_tool_calls"`
	PreviousResponseID any                   `json:"previous_response_id"`
	Conversation       *responseConversation `json:"conversation,omitempty"`
	Prompt             any                   `json:"prompt"`
	Reasoning          map[string]any        `json:"reasoning"`
	SafetyIdentifier   any                   `json:"safety_identifier"`
	ServiceTier        string                `json:"service_tier"`
	Store              bool                  `json:"store"`
	Temperature        float64               `json:"temperature"`
	Text               map[string]any        `json:"text"`
	ToolChoice         any                   `json:"tool_choice"`
	Tools              []any                 `json:"tools"`
	TopLogprobs        int                   `json:"top_logprobs"`
	TopP               float64               `json:"top_p"`
	Truncation         string                `json:"truncation"`
	Usage              *responseUsage        `json:"usage"`
	User               any                   `json:"user"`
	Metadata           map[string]string     `json:"metadata"`
}

func (e *ResponsesStreamEncoder) startReasoningContent(event llm.StreamEvent, block llm.ReasoningBlock) error {
	if block.Signature != "" || block.RedactedData != "" {
		return fmt.Errorf("reasoning block contains provider-only state")
	}
	state := &responsesStreamBlock{
		kind:        "reasoning",
		outputIndex: len(e.output),
		itemID:      fmt.Sprintf("rs_gateway_%d", len(e.output)),
	}
	e.blocks[event.Index] = state
	item := responseOutputItem{
		ID:      state.itemID,
		Type:    "reasoning",
		Status:  "in_progress",
		Summary: []responseSummaryPart{},
	}
	e.output = append(e.output, item)
	if err := e.write("response.output_item.added", map[string]any{
		"output_index": state.outputIndex,
		"item":         item,
	}); err != nil {
		return err
	}
	if err := e.write("response.reasoning_summary_part.added", map[string]any{
		"item_id":       state.itemID,
		"output_index":  state.outputIndex,
		"summary_index": 0,
		"part":          responseSummaryPart{Type: "summary_text", Text: ""},
	}); err != nil {
		return err
	}
	if block.Text == "" {
		return nil
	}
	state.text.WriteString(block.Text)
	return e.writeReasoningSummaryDelta(state, block.Text)
}

func (e *ResponsesStreamEncoder) writeReasoningDelta(event llm.StreamEvent) error {
	state, ok := e.blocks[event.Index]
	if !ok || state.kind != "reasoning" {
		return fmt.Errorf("reasoning_delta for unopened reasoning block %d", event.Index)
	}
	if event.ReasoningDelta == "" {
		return nil
	}
	state.text.WriteString(event.ReasoningDelta)
	return e.writeReasoningSummaryDelta(state, event.ReasoningDelta)
}

func (e *ResponsesStreamEncoder) stopReasoningContent(state *responsesStreamBlock) error {
	text := state.text.String()
	if err := e.write("response.reasoning_summary_text.done", map[string]any{
		"item_id":       state.itemID,
		"output_index":  state.outputIndex,
		"summary_index": 0,
		"text":          text,
	}); err != nil {
		return err
	}
	part := responseSummaryPart{Type: "summary_text", Text: text}
	if err := e.write("response.reasoning_summary_part.done", map[string]any{
		"item_id":       state.itemID,
		"output_index":  state.outputIndex,
		"summary_index": 0,
		"part":          part,
	}); err != nil {
		return err
	}
	e.output[state.outputIndex].Status = "completed"
	e.output[state.outputIndex].Summary = []responseSummaryPart{part}
	return e.write("response.output_item.done", map[string]any{
		"output_index": state.outputIndex,
		"item":         e.output[state.outputIndex],
	})
}

func (e *ResponsesStreamEncoder) writeReasoningSummaryDelta(state *responsesStreamBlock, delta string) error {
	fields := map[string]any{
		"item_id":       state.itemID,
		"output_index":  state.outputIndex,
		"summary_index": 0,
		"delta":         delta,
	}
	e.addObfuscation(fields)
	return e.write("response.reasoning_summary_text.delta", fields)
}

type responsesRequest struct {
	Model              string                   `json:"model"`
	Instructions       json.RawMessage          `json:"instructions,omitempty"`
	Input              json.RawMessage          `json:"input,omitempty"`
	Tools              []responseTool           `json:"tools,omitempty"`
	ToolChoice         json.RawMessage          `json:"tool_choice,omitempty"`
	ParallelToolCalls  *bool                    `json:"parallel_tool_calls,omitempty"`
	MaxOutputTokens    *int                     `json:"max_output_tokens,omitempty"`
	Temperature        *float64                 `json:"temperature,omitempty"`
	TopP               *float64                 `json:"top_p,omitempty"`
	Reasoning          *responseReasoningConfig `json:"reasoning,omitempty"`
	Text               json.RawMessage          `json:"text,omitempty"`
	PreviousResponseID string                   `json:"previous_response_id,omitempty"`
	Conversation       json.RawMessage          `json:"conversation,omitempty"`
	Store              *bool                    `json:"store,omitempty"`
	Background         *bool                    `json:"background,omitempty"`
	Stream             bool                     `json:"stream,omitempty"`
}

type responseReasoningConfig struct {
	Context         string `json:"context,omitempty"`
	Effort          string `json:"effort,omitempty"`
	GenerateSummary string `json:"generate_summary,omitempty"`
	Mode            string `json:"mode,omitempty"`
	Summary         string `json:"summary,omitempty"`
}

type responseInputItem struct {
	Type      string          `json:"type,omitempty"`
	Role      string          `json:"role,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments string          `json:"arguments,omitempty"`
	Output    json.RawMessage `json:"output,omitempty"`
}

type responseContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
	FileID   string `json:"file_id,omitempty"`
	FileData string `json:"file_data,omitempty"`
	FileURL  string `json:"file_url,omitempty"`
	Filename string `json:"filename,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

type responseTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      bool            `json:"strict,omitempty"`
}

type responseConversation struct {
	ID string `json:"id"`
}

type responseObject struct {
	ID                 string                `json:"id"`
	Object             string                `json:"object"`
	CreatedAt          int64                 `json:"created_at"`
	CompletedAt        int64                 `json:"completed_at,omitempty"`
	Status             string                `json:"status"`
	Error              any                   `json:"error"`
	IncompleteDetails  any                   `json:"incomplete_details"`
	Model              string                `json:"model"`
	PreviousResponseID string                `json:"previous_response_id,omitempty"`
	Conversation       *responseConversation `json:"conversation,omitempty"`
	Background         bool                  `json:"background"`
	Store              bool                  `json:"store"`
	Output             []responseOutputItem  `json:"output"`
	OutputText         string                `json:"output_text,omitempty"`
	Usage              responseUsage         `json:"usage"`
}

type responseWebSearchAction struct {
	Type    string   `json:"type"`
	Queries []string `json:"queries,omitempty"`
}

type responseOutputItem struct {
	ID        string                   `json:"id"`
	Type      string                   `json:"type"`
	Status    string                   `json:"status,omitempty"`
	Role      string                   `json:"role,omitempty"`
	Content   []responseOutputPart     `json:"content,omitempty"`
	Summary   []responseSummaryPart    `json:"summary,omitempty"`
	Action    *responseWebSearchAction `json:"action,omitempty"`
	CallID    string                   `json:"call_id,omitempty"`
	Name      string                   `json:"name,omitempty"`
	Arguments string                   `json:"arguments,omitempty"`
}

type responseSummaryPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type responseURLCitation struct {
	Type       string `json:"type"`
	StartIndex int    `json:"start_index"`
	EndIndex   int    `json:"end_index"`
	URL        string `json:"url"`
	Title      string `json:"title"`
}

type responseOutputPart struct {
	Type        string `json:"type"`
	Text        string `json:"text,omitempty"`
	Refusal     string `json:"refusal,omitempty"`
	Annotations []any  `json:"annotations,omitempty"`
}

type responseUsage struct {
	InputTokens        int64                      `json:"input_tokens"`
	InputTokensDetails responseInputTokenDetails  `json:"input_tokens_details"`
	OutputTokens       int64                      `json:"output_tokens"`
	OutputTokensDetail responseOutputTokenDetails `json:"output_tokens_details"`
	TotalTokens        int64                      `json:"total_tokens"`
}

type responseInputTokenDetails struct {
	CachedTokens     int64 `json:"cached_tokens,omitempty"`
	CacheWriteTokens int64 `json:"cache_write_tokens,omitempty"`
}

type responseOutputTokenDetails struct {
	ReasoningTokens int64 `json:"reasoning_tokens,omitempty"`
}
