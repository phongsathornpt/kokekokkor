package handler

// anthropic.handler.go — Anthropic surface by endpoint: entrypoint dispatch, messages->openai/gemini, codecs, proxy.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

// anthropic.handler.go groups the Anthropic entrypoint by endpoint name:
// ServeHTTP dispatch (anthropic_handler.go), POST /v1/messages -> OpenAI upstream
// and -> Gemini upstream, plus Anthropic native proxy.
type AnthropicHandler struct {
	target     *provider.Target
	router     provider.Router
	forwarder  Forwarder
	translator AnthropicTranslator
	gateway    GatewayExecutor
}

// WithGateway attaches a gateway executor (validate -> usecase -> respond).
func (h *AnthropicHandler) WithGateway(gateway GatewayExecutor) *AnthropicHandler {
	h.gateway = gateway
	return h
}

func NewAnthropicRoutedHandler(router provider.Router, target *provider.Target, forwarder Forwarder, translator AnthropicTranslator) *AnthropicHandler {
	return &AnthropicHandler{target: target, router: router, forwarder: forwarder, translator: translator}
}

func (h *AnthropicHandler) Ready() bool { return h.target != nil || h.router != nil }

func (h *AnthropicHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Reject non-POST before routing. The router registers this handler behind
	// the method-agnostic /v1/ prefix as well as the exact POST /v1/messages
	// pattern, so a GET to /v1/messages would otherwise be proxied to whatever
	// protocol the model resolves to and answer in the wrong vendor's envelope.
	if r.Method != http.MethodPost {
		writeAnthropicMethodNotAllowed(w)
		return
	}
	if h.router == nil {
		h.serveLegacy(w, r)
		return
	}
	model, ok := cachedRequestModel(r.Context())
	if !ok {
		model = anthropicRequestModel(r)
	}
	plan, hasPlan := cachedRoutePlan(r.Context(), provider.ProtocolAnthropic, model)
	var err error
	if !hasPlan {
		plan, err = h.router.Resolve(r.Context(), provider.Request{Protocol: provider.ProtocolAnthropic, Model: model})
	}
	if err != nil {
		status := http.StatusBadGateway
		message := err.Error()
		if errors.Is(err, provider.ErrNoRoute) {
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
	h.serveUpstreamAttempts(w, r, plan, model, body)
}

// serveUpstreamAttempts iterates the route plan and forwards each attempt.
// Native Anthropic targets keep the transparent fast path; cross-protocol
// attempts delegate to per-upstream handlers. Returning means the response
// was committed exactly once; falling through means try the next attempt.
func (h *AnthropicHandler) serveUpstreamAttempts(w http.ResponseWriter, r *http.Request, plan provider.Plan, model string, body []byte) {
	var lastErr error
	for i, attempt := range plan.Attempts {
		allowFallback := i < len(plan.Attempts)-1
		switch attempt.Target.EffectiveProtocol() {
		case provider.ProtocolAnthropic:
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

// serveNativeAttempt forwards to a same-protocol Anthropic upstream,
// rewriting only the top-level model alias. It reports done=true when the
// response was committed (including invalid-request errors). A non-nil error
// is always a pre-commit failure: ServeHTTPTo returns nil once committed.
func (h *AnthropicHandler) serveNativeAttempt(w http.ResponseWriter, r *http.Request, attempt provider.Attempt, body []byte, model string, allowFallback bool) (bool, error) {
	attemptBody := body
	if attempt.Model != model {
		rewritten, err := RewriteTopLevelModel(body, attempt.Model)
		if err != nil {
			writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
			return true, nil
		}
		attemptBody = rewritten
	}
	if err := h.forwarder.ServeHTTPTo(w, CloneWithBody(r, attemptBody), attempt.Target, allowFallback); err != nil {
		return false, err
	}
	return true, nil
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

// writeAnthropicMethodNotAllowed answers 405 in the Anthropic envelope, with
// the Allow header RFC 9110 §15.5.10 requires. Both registered Anthropic
// routes accept POST only.
func writeAnthropicMethodNotAllowed(w http.ResponseWriter) {
	w.Header().Set("Allow", http.MethodPost)
	writeAnthropicError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed: this endpoint accepts POST only")
}

// AnthropicTranslator is the translator surface used by AnthropicHandler.
type AnthropicTranslator interface {
	anthropicCrossProtocolTranslator
	anthropicGeminiCrossProtocolTranslator
	anthropicGeminiStreamCrossProtocolTranslator
}

type AnthropicProxy struct {
	Proxy
}

func NewAnthropicProxyWithBearerTokenResolver(logger *slog.Logger, defaultVersion string, bearerTokens BearerTokenResolver) *AnthropicProxy {
	return &AnthropicProxy{Proxy: *NewProxy(Options{
		Logger:          logger,
		Label:           "Anthropic",
		StripHeaders:    []string{"Authorization", "X-Api-Key"},
		DefaultHeaders:  map[string]string{"Anthropic-Version": defaultVersion},
		ApplyCredential: anthropicApplyCredential,
	}, bearerTokens)}
}

func anthropicApplyCredential(req *http.Request, bearerToken string, target provider.Target) {
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
		return
	}
	if target.APIKey != "" {
		req.Header.Set("X-Api-Key", target.APIKey)
	}
}

// anthropicOpenAITranslationCodes classifies translation failures for Anthropic
// clients; the same codes apply to every upstream protocol.
var anthropicOpenAITranslationCodes = ErrorCodes{
	Response:    "api_error",
	Request:     "invalid_request_error",
	Unsupported: "invalid_request_error",
}

var anthropicOpenAIResponseCodes = ErrorCodes{
	Upstream: "api_error",
	Label:    "OpenAI",
}

var anthropicGeminiResponseCodes = ErrorCodes{
	Upstream: "api_error",
	Label:    "Gemini",
}

type anthropicCrossProtocolTranslator interface {
	AnthropicMessagesToOpenAI(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamCallResponse, error)
	AnthropicMessagesToOpenAIStream(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamStreamResponse, error)
}

func (h *AnthropicHandler) serveOpenAIAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		err := llm.CompatibilityError{
			Feature: "operation",
			Reason:  fmt.Sprintf("Anthropic operation %s %s has no OpenAI translation yet", r.Method, r.URL.Path),
		}
		if allowFallback {
			return false, err
		}
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return true, nil
	}
	if h.translator == nil {
		return false, errors.New("cross-protocol translator is not configured")
	}

	stream, err := MessagesRequestStreams(body)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return true, nil
	}
	if stream {
		return h.serveOpenAIStreamAttempt(w, r, body, attempt, allowFallback)
	}
	return h.serveOpenAIBufferedAttempt(w, r, body, attempt, allowFallback)
}

func (h *AnthropicHandler) serveOpenAIBufferedAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	if h.gateway != nil && attempt.Target.EffectiveProtocol() != provider.ProtocolAnthropic {
		return h.serveGatewayBuffered(w, r, body, attempt, allowFallback, anthropicOpenAIResponseCodes)
	}
	response, err := h.translator.AnthropicMessagesToOpenAI(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := anthropicHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, anthropicOpenAIResponseCodes, writeAnthropicError)
}

func (h *AnthropicHandler) serveOpenAIStreamAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	response, err := h.translator.AnthropicMessagesToOpenAIStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := anthropicHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedStreamResponse(w, response, allowFallback, anthropicOpenAIResponseCodes, writeAnthropicError)
}

func anthropicHandleCrossProtocolError(w http.ResponseWriter, err error, allowFallback bool) (bool, error) {
	return HandleTranslationError(w, err, allowFallback, anthropicOpenAITranslationCodes, writeAnthropicError)
}

// serveGatewayBuffered validates the buffered cross-protocol attempt, sends a
// transport-neutral call to the gateway usecase, then writes the usecase
// result as the HTTP response (validate -> usecase -> respond).
func (h *AnthropicHandler) serveGatewayBuffered(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool, codes ErrorCodes) (bool, error) {
	return serveGatewayBuffered(w, r, body, attempt, allowFallback, codes, provider.ProtocolAnthropic, h.gateway, anthropicHandleCrossProtocolError, writeAnthropicError)
}

type anthropicGeminiCrossProtocolTranslator interface {
	AnthropicMessagesToGemini(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamCallResponse, error)
}

type anthropicGeminiStreamCrossProtocolTranslator interface {
	AnthropicMessagesToGeminiStream(context.Context, provider.Target, string, http.Header, []byte) (provider.UpstreamStreamResponse, error)
}

func (h *AnthropicHandler) serveGeminiAttempt(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool) (bool, error) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		err := llm.CompatibilityError{Feature: "operation", Reason: fmt.Sprintf("Anthropic operation %s %s has no Gemini translation yet", r.Method, r.URL.Path)}
		if allowFallback {
			return false, err
		}
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return true, nil
	}
	stream, err := MessagesRequestStreams(body)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return true, nil
	}
	if stream {
		translator, ok := h.translator.(anthropicGeminiStreamCrossProtocolTranslator)
		if !ok {
			return false, errors.New("Gemini stream cross-protocol translator is not configured")
		}
		response, err := translator.AnthropicMessagesToGeminiStream(r.Context(), attempt.Target, attempt.Model, r.Header, body)
		if done, retryErr := anthropicHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
			return done, retryErr
		}
		return WriteTranslatedStreamResponse(w, response, allowFallback, anthropicGeminiResponseCodes, writeAnthropicError)
	}
	if h.gateway != nil && attempt.Target.EffectiveProtocol() != provider.ProtocolAnthropic {
		return h.serveGatewayBuffered(w, r, body, attempt, allowFallback, anthropicGeminiResponseCodes)
	}
	translator, ok := h.translator.(anthropicGeminiCrossProtocolTranslator)
	if !ok {
		return false, errors.New("Gemini cross-protocol translator is not configured")
	}
	response, err := translator.AnthropicMessagesToGemini(r.Context(), attempt.Target, attempt.Model, r.Header, body)
	if done, retryErr := anthropicHandleCrossProtocolError(w, err, allowFallback); done || retryErr != nil {
		return done, retryErr
	}
	return WriteTranslatedResponse(w, response, allowFallback, anthropicGeminiResponseCodes, writeAnthropicError)
}

func MessagesRequestStreams(data []byte) (bool, error) {
	stream, err := StreamFlag(data)
	if err != nil {
		return false, fmt.Errorf("decode Anthropic stream flag: %w", err)
	}
	return stream, nil
}

type streamUsage struct {
	InputTokens              *int64 `json:"input_tokens,omitempty"`
	OutputTokens             *int64 `json:"output_tokens,omitempty"`
	CacheReadInputTokens     *int64 `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens,omitempty"`
}

func DecodeMessagesStream(r io.Reader, emit func(llm.StreamEvent) error) error {
	started := false
	stopped := false
	var usage llm.Usage
	thinkingBlocks := make(map[int]bool)
	thinkingStarted := make(map[int]bool)
	var pendingStop llm.StopReason
	var pendingSequence string

	err := Decode(r, func(event llm.Event) error {
		if len(event.Data) == 0 {
			return nil
		}
		var envelope struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(event.Data, &envelope); err != nil {
			return fmt.Errorf("decode Anthropic stream event: %w", err)
		}

		switch envelope.Type {
		case "ping":
			return nil

		case "message_start":
			var wire struct {
				Message struct {
					ID    string      `json:"id"`
					Model string      `json:"model"`
					Usage streamUsage `json:"usage"`
				} `json:"message"`
			}
			if err := json.Unmarshal(event.Data, &wire); err != nil {
				return err
			}
			started = true
			if err := emit(llm.StreamEvent{
				Type:       llm.StreamEventResponseStart,
				ResponseID: wire.Message.ID,
				Model:      wire.Message.Model,
			}); err != nil {
				return err
			}
			mergeStreamUsage(&usage, wire.Message.Usage)
			copyUsage := usage
			return emit(llm.StreamEvent{Type: llm.StreamEventUsage, Usage: &copyUsage})

		case "content_block_start":
			var wire struct {
				Index        int `json:"index"`
				ContentBlock struct {
					Type     string          `json:"type"`
					Text     string          `json:"text,omitempty"`
					Thinking string          `json:"thinking,omitempty"`
					ID       string          `json:"id,omitempty"`
					Name     string          `json:"name,omitempty"`
					Input    json.RawMessage `json:"input,omitempty"`
				} `json:"content_block"`
			}
			if err := json.Unmarshal(event.Data, &wire); err != nil {
				return err
			}
			switch wire.ContentBlock.Type {
			case "text":
				if err := emit(llm.StreamEvent{
					Type:  llm.StreamEventContentStart,
					Index: wire.Index,
					Block: llm.TextBlock{Text: wire.ContentBlock.Text},
				}); err != nil {
					return err
				}
				if wire.ContentBlock.Text != "" {
					return emit(llm.StreamEvent{Type: llm.StreamEventTextDelta, Index: wire.Index, TextDelta: wire.ContentBlock.Text})
				}
				return nil
			case "tool_use":
				arguments := wire.ContentBlock.Input
				if len(arguments) == 0 || string(arguments) == "null" {
					arguments = json.RawMessage(`{}`)
				}
				return emit(llm.StreamEvent{
					Type:  llm.StreamEventToolCallStart,
					Index: wire.Index,
					Block: llm.ToolCallBlock{
						ID:        wire.ContentBlock.ID,
						Name:      wire.ContentBlock.Name,
						Arguments: arguments,
					},
				})
			case "thinking":
				thinkingBlocks[wire.Index] = true
				if wire.ContentBlock.Thinking == "" {
					return nil
				}
				thinkingStarted[wire.Index] = true
				if err := emit(llm.StreamEvent{Type: llm.StreamEventContentStart, Index: wire.Index, Block: llm.ReasoningBlock{}}); err != nil {
					return err
				}
				return emit(llm.StreamEvent{Type: llm.StreamEventReasoningDelta, Index: wire.Index, ReasoningDelta: wire.ContentBlock.Thinking})
			case "redacted_thinking":
				thinkingBlocks[wire.Index] = true
				return nil
			default:
				return fmt.Errorf("unsupported Anthropic stream content block %q", wire.ContentBlock.Type)
			}

		case "content_block_delta":
			var wire struct {
				Index int `json:"index"`
				Delta struct {
					Type        string `json:"type"`
					Text        string `json:"text,omitempty"`
					PartialJSON string `json:"partial_json,omitempty"`
					Thinking    string `json:"thinking,omitempty"`
				} `json:"delta"`
			}
			if err := json.Unmarshal(event.Data, &wire); err != nil {
				return err
			}
			switch wire.Delta.Type {
			case "text_delta":
				return emit(llm.StreamEvent{Type: llm.StreamEventTextDelta, Index: wire.Index, TextDelta: wire.Delta.Text})
			case "input_json_delta":
				return emit(llm.StreamEvent{
					Type:  llm.StreamEventToolCallDelta,
					Index: wire.Index,
					ToolCallDelta: &llm.ToolCallDelta{
						ArgumentsDelta: wire.Delta.PartialJSON,
					},
				})
			case "thinking_delta":
				if !thinkingBlocks[wire.Index] {
					return fmt.Errorf("Anthropic thinking delta for unopened block %d", wire.Index)
				}
				if !thinkingStarted[wire.Index] {
					thinkingStarted[wire.Index] = true
					if err := emit(llm.StreamEvent{Type: llm.StreamEventContentStart, Index: wire.Index, Block: llm.ReasoningBlock{}}); err != nil {
						return err
					}
				}
				if wire.Delta.Thinking == "" {
					return nil
				}
				return emit(llm.StreamEvent{Type: llm.StreamEventReasoningDelta, Index: wire.Index, ReasoningDelta: wire.Delta.Thinking})
			case "signature_delta":
				if !thinkingBlocks[wire.Index] {
					return fmt.Errorf("Anthropic signature delta for unopened block %d", wire.Index)
				}
				return nil
			default:
				return fmt.Errorf("unsupported Anthropic stream delta %q", wire.Delta.Type)
			}

		case "content_block_stop":
			var wire struct {
				Index int `json:"index"`
			}
			if err := json.Unmarshal(event.Data, &wire); err != nil {
				return err
			}
			if thinkingBlocks[wire.Index] {
				delete(thinkingBlocks, wire.Index)
				started := thinkingStarted[wire.Index]
				delete(thinkingStarted, wire.Index)
				if !started {
					return nil
				}
			}
			return emit(llm.StreamEvent{Type: llm.StreamEventContentStop, Index: wire.Index})

		case "message_delta":
			var wire struct {
				Delta struct {
					StopReason   string  `json:"stop_reason"`
					StopSequence *string `json:"stop_sequence"`
				} `json:"delta"`
				Usage streamUsage `json:"usage"`
			}
			if err := json.Unmarshal(event.Data, &wire); err != nil {
				return err
			}
			if wire.Delta.StopReason != "" {
				pendingStop = decodeAnthropicStopReason(wire.Delta.StopReason)
				if pendingStop == llm.StopReasonUnknown {
					return fmt.Errorf("unsupported Anthropic stop_reason %q", wire.Delta.StopReason)
				}
			}
			if wire.Delta.StopSequence != nil {
				pendingSequence = *wire.Delta.StopSequence
			}
			mergeStreamUsage(&usage, wire.Usage)
			copyUsage := usage
			return emit(llm.StreamEvent{Type: llm.StreamEventUsage, Usage: &copyUsage})

		case "message_stop":
			if pendingStop == "" || pendingStop == llm.StopReasonUnknown {
				return fmt.Errorf("Anthropic stream ended without a supported stop_reason")
			}
			stopped = true
			return emit(llm.StreamEvent{
				Type:         llm.StreamEventResponseStop,
				StopReason:   pendingStop,
				StopSequence: pendingSequence,
			})

		case "error":
			var wire struct {
				Error struct {
					Type    string `json:"type"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(event.Data, &wire); err != nil {
				return err
			}
			stopped = true
			return emit(llm.StreamEvent{
				Type: llm.StreamEventError,
				Error: &llm.StreamError{
					Code:      wire.Error.Type,
					Message:   wire.Error.Message,
					Retryable: anthropicStreamErrorRetryable(wire.Error.Type),
				},
			})

		default:
			return fmt.Errorf("unsupported Anthropic stream event %q", envelope.Type)
		}
	})
	if err != nil {
		return err
	}
	if started && !stopped {
		return fmt.Errorf("Anthropic stream ended before message_stop")
	}
	return nil
}

func anthropicStreamErrorRetryable(code string) bool {
	switch code {
	case "overloaded_error", "rate_limit_error":
		return true
	default:
		return false
	}
}

func mergeStreamUsage(dst *llm.Usage, wire streamUsage) {
	if wire.InputTokens != nil {
		dst.InputTokens = *wire.InputTokens
	}
	if wire.OutputTokens != nil {
		dst.OutputTokens = *wire.OutputTokens
	}
	if wire.CacheReadInputTokens != nil {
		dst.CacheReadTokens = *wire.CacheReadInputTokens
	}
	if wire.CacheCreationInputTokens != nil {
		dst.CacheWriteTokens = *wire.CacheCreationInputTokens
	}
}

type MessagesStreamEncoder struct {
	w           io.Writer
	id          string
	model       string
	started     bool
	latestUsage llm.Usage
}

func NewMessagesStreamEncoder(w io.Writer) *MessagesStreamEncoder {
	return &MessagesStreamEncoder{w: w}
}

func (e *MessagesStreamEncoder) Encode(event llm.StreamEvent) error {
	switch event.Type {
	case llm.StreamEventResponseStart:
		e.id = event.ResponseID
		e.model = event.Model
		e.started = true
		return e.write("message_start", map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id":            e.id,
				"type":          "message",
				"role":          "assistant",
				"content":       []any{},
				"model":         e.model,
				"stop_reason":   nil,
				"stop_sequence": nil,
				"usage": map[string]any{
					"input_tokens":  0,
					"output_tokens": 0,
				},
			},
		})

	case llm.StreamEventContentStart:
		block, ok := event.Block.(llm.TextBlock)
		if !ok {
			return fmt.Errorf("content_start block is %T", event.Block)
		}
		return e.write("content_block_start", map[string]any{
			"type":  "content_block_start",
			"index": event.Index,
			"content_block": map[string]any{
				"type": "text",
				"text": block.Text,
			},
		})

	case llm.StreamEventToolCallStart:
		block, ok := event.Block.(llm.ToolCallBlock)
		if !ok {
			return fmt.Errorf("tool_call_start block is %T", event.Block)
		}
		return e.write("content_block_start", map[string]any{
			"type":  "content_block_start",
			"index": event.Index,
			"content_block": map[string]any{
				"type":  "tool_use",
				"id":    block.ID,
				"name":  block.Name,
				"input": map[string]any{},
			},
		})

	case llm.StreamEventTextDelta:
		return e.write("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": event.Index,
			"delta": map[string]any{
				"type": "text_delta",
				"text": event.TextDelta,
			},
		})

	case llm.StreamEventToolCallDelta:
		if event.ToolCallDelta == nil {
			return fmt.Errorf("tool_call_delta is missing delta payload")
		}
		return e.write("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": event.Index,
			"delta": map[string]any{
				"type":         "input_json_delta",
				"partial_json": event.ToolCallDelta.ArgumentsDelta,
			},
		})

	case llm.StreamEventContentStop:
		return e.write("content_block_stop", map[string]any{
			"type":  "content_block_stop",
			"index": event.Index,
		})

	case llm.StreamEventUsage:
		if event.Usage != nil {
			e.latestUsage = *event.Usage
		}
		return nil

	case llm.StreamEventResponseStop:
		stopReason, err := encodeAnthropicStopReason(event.StopReason)
		if err != nil {
			return err
		}
		var stopSequence any
		if event.StopSequence != "" {
			stopSequence = event.StopSequence
		}
		if err := e.write("message_delta", map[string]any{
			"type": "message_delta",
			"delta": map[string]any{
				"stop_reason":   stopReason,
				"stop_sequence": stopSequence,
			},
			"usage": map[string]any{
				"input_tokens":                e.latestUsage.InputTokens,
				"output_tokens":               e.latestUsage.OutputTokens,
				"cache_read_input_tokens":     e.latestUsage.CacheReadTokens,
				"cache_creation_input_tokens": e.latestUsage.CacheWriteTokens,
			},
		}); err != nil {
			return err
		}
		return e.write("message_stop", map[string]any{"type": "message_stop"})

	case llm.StreamEventReasoningDelta:
		return fmt.Errorf("reasoning stream events are not supported by Anthropic translation")
	case llm.StreamEventError:
		if event.Error == nil {
			return fmt.Errorf("stream error is missing error payload")
		}
		code := event.Error.Code
		if code == "" {
			code = "api_error"
		}
		return e.write("error", map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    code,
				"message": event.Error.Message,
			},
		})
	default:
		return fmt.Errorf("unsupported canonical stream event %q", event.Type)
	}
}

func (e *MessagesStreamEncoder) write(name string, value any) error {
	return WriteJSON(e.w, name, value)
}

type messagesResponse struct {
	ID           string          `json:"id"`
	Type         string          `json:"type"`
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	Model        string          `json:"model"`
	StopReason   string          `json:"stop_reason"`
	StopSequence *string         `json:"stop_sequence"`
	Usage        messagesUsage   `json:"usage"`
}

type messagesUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens,omitempty"`
}

func DecodeMessagesResponse(data []byte) (llm.Response, error) {
	var wire messagesResponse
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Response{}, fmt.Errorf("decode Anthropic Messages response: %w", err)
	}
	if wire.Role != "" && wire.Role != "assistant" {
		return llm.Response{}, fmt.Errorf("unexpected Anthropic response role %q", wire.Role)
	}
	content, err := decodeAnthropicContent(wire.Content)
	if err != nil {
		return llm.Response{}, fmt.Errorf("decode Anthropic response content: %w", err)
	}

	metadata, err := TopLevelMetadata(data, "id", "type", "role", "content", "model", "stop_reason", "stop_sequence", "usage")
	if err != nil {
		return llm.Response{}, fmt.Errorf("decode Anthropic response metadata: %w", err)
	}
	if metadata == nil {
		metadata = make(map[string]json.RawMessage)
	}

	response := llm.Response{
		ID:         wire.ID,
		Model:      wire.Model,
		Content:    content,
		StopReason: decodeAnthropicStopReason(wire.StopReason),
		Usage: llm.Usage{
			InputTokens:      wire.Usage.InputTokens,
			OutputTokens:     wire.Usage.OutputTokens,
			CacheReadTokens:  wire.Usage.CacheReadInputTokens,
			CacheWriteTokens: wire.Usage.CacheCreationInputTokens,
		},
		Metadata: metadata,
	}
	if wire.StopSequence != nil {
		response.StopSequence = *wire.StopSequence
	}
	return response, nil
}

func EncodeMessagesResponse(response llm.Response) ([]byte, error) {
	content, err := encodeAnthropicContent(response.Content)
	if err != nil {
		return nil, fmt.Errorf("encode Anthropic response content: %w", err)
	}
	stopReason, err := encodeAnthropicStopReason(response.StopReason)
	if err != nil {
		return nil, err
	}
	var stopSequence *string
	if response.StopSequence != "" {
		value := response.StopSequence
		stopSequence = &value
	}

	wire := messagesResponse{
		ID:           response.ID,
		Type:         "message",
		Role:         "assistant",
		Content:      content,
		Model:        response.Model,
		StopReason:   stopReason,
		StopSequence: stopSequence,
		Usage: messagesUsage{
			InputTokens:              response.Usage.InputTokens,
			OutputTokens:             response.Usage.OutputTokens,
			CacheReadInputTokens:     response.Usage.CacheReadTokens,
			CacheCreationInputTokens: response.Usage.CacheWriteTokens,
		},
	}
	known, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode Anthropic Messages response: %w", err)
	}
	return MergeMetadata(known, response.Metadata)
}

var anthropicStopReasons = map[string]llm.StopReason{
	"end_turn":      llm.StopReasonEndTurn,
	"max_tokens":    llm.StopReasonMaxTokens,
	"stop_sequence": llm.StopReasonStopSequence,
	"tool_use":      llm.StopReasonToolUse,
	"refusal":       llm.StopReasonContentBlock,
}

var anthropicStopReasonValues = map[llm.StopReason]string{
	llm.StopReasonEndTurn:      "end_turn",
	llm.StopReasonMaxTokens:    "max_tokens",
	llm.StopReasonStopSequence: "stop_sequence",
	llm.StopReasonToolUse:      "tool_use",
	llm.StopReasonContentBlock: "refusal",
}

func decodeAnthropicStopReason(reason string) llm.StopReason {
	return DecodeStopReason(reason, anthropicStopReasons)
}

func encodeAnthropicStopReason(reason llm.StopReason) (string, error) {
	return EncodeStopReason(reason, "for Anthropic response", anthropicStopReasonValues)
}

var anthropicRoles = map[string]llm.Role{
	"user":      llm.RoleUser,
	"assistant": llm.RoleAssistant,
}

type messagesRequest struct {
	Model        string             `json:"model"`
	MaxTokens    *int               `json:"max_tokens,omitempty"`
	System       json.RawMessage    `json:"system,omitempty"`
	Messages     []anthropicMessage `json:"messages"`
	Tools        []anthropicTool    `json:"tools,omitempty"`
	ToolChoice   json.RawMessage    `json:"tool_choice,omitempty"`
	Thinking     json.RawMessage    `json:"thinking,omitempty"`
	OutputConfig json.RawMessage    `json:"output_config,omitempty"`
	Stop         []string           `json:"stop_sequences,omitempty"`
	Temperature  *float64           `json:"temperature,omitempty"`
	TopP         *float64           `json:"top_p,omitempty"`
}

type anthropicMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type anthropicContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	Data      string          `json:"data,omitempty"`
	Source    json.RawMessage `json:"source,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

type anthropicTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

func DecodeMessagesRequest(data []byte) (llm.Request, error) {
	var wire messagesRequest
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Request{}, fmt.Errorf("decode Anthropic Messages request: %w", err)
	}

	metadata, err := TopLevelMetadata(data, "model", "max_tokens", "system", "messages", "tools", "tool_choice", "thinking", "output_config", "stop_sequences", "temperature", "top_p")
	if err != nil {
		return llm.Request{}, fmt.Errorf("decode Anthropic Messages metadata: %w", err)
	}
	if metadata == nil {
		metadata = make(map[string]json.RawMessage)
	}

	request := llm.Request{
		Model:           wire.Model,
		MaxOutputTokens: wire.MaxTokens,
		Temperature:     wire.Temperature,
		TopP:            wire.TopP,
		Stop:            append([]string(nil), wire.Stop...),
		Metadata:        metadata,
	}

	if RawNonNull(wire.System) {
		blocks, err := decodeAnthropicContent(wire.System)
		if err != nil {
			return llm.Request{}, fmt.Errorf("decode Anthropic system: %w", err)
		}
		request.Messages = append(request.Messages, llm.Message{Role: llm.RoleSystem, Content: blocks})
	}

	for _, message := range wire.Messages {
		role, err := decodeAnthropicRole(message.Role)
		if err != nil {
			return llm.Request{}, err
		}
		blocks, err := decodeAnthropicContent(message.Content)
		if err != nil {
			return llm.Request{}, err
		}
		request.Messages = append(request.Messages, llm.Message{Role: role, Content: blocks})
	}

	for _, tool := range wire.Tools {
		request.Tools = append(request.Tools, llm.Tool{
			Name:        tool.Name,
			Description: tool.Description,
			InputSchema: CloneRaw(tool.InputSchema),
		})
	}

	if RawNonNull(wire.ToolChoice) {
		choice, err := decodeAnthropicToolChoice(wire.ToolChoice)
		if err != nil {
			return llm.Request{}, err
		}
		request.ToolChoice = choice
	}
	if RawNonNull(wire.Thinking) {
		reasoning, err := decodeAnthropicThinking(wire.Thinking)
		if err != nil {
			return llm.Request{}, err
		}
		request.Reasoning = reasoning
	}
	if RawNonNull(wire.OutputConfig) {
		effort, format, extras, err := decodeAnthropicOutputConfig(wire.OutputConfig)
		if err != nil {
			return llm.Request{}, err
		}
		if effort != "" {
			if request.Reasoning == nil {
				request.Reasoning = &llm.ReasoningConfig{Enabled: true}
			}
			request.Reasoning.Effort = effort
		}
		request.ResponseFormat = format
		if len(extras) != 0 {
			if request.Metadata == nil {
				request.Metadata = make(map[string]json.RawMessage)
			}
			request.Metadata["anthropic.output_config"] = extras
		}
	}

	if err := request.Validate(); err != nil {
		return llm.Request{}, fmt.Errorf("validate Anthropic Messages request: %w", err)
	}
	return request, nil
}

func EncodeMessagesRequest(request llm.Request) ([]byte, error) {
	if err := request.Validate(); err != nil {
		return nil, fmt.Errorf("validate canonical request: %w", err)
	}
	if request.MaxOutputTokens == nil {
		return nil, fmt.Errorf("Anthropic Messages requires max output tokens")
	}

	wire := messagesRequest{
		Model:       request.Model,
		MaxTokens:   request.MaxOutputTokens,
		Temperature: request.Temperature,
		TopP:        request.TopP,
		Stop:        append([]string(nil), request.Stop...),
	}

	var systemBlocks []llm.ContentBlock
	for _, message := range request.Messages {
		switch message.Role {
		case llm.RoleSystem, llm.RoleDeveloper:
			systemBlocks = append(systemBlocks, message.Content...)
		case llm.RoleUser, llm.RoleAssistant:
			content, err := encodeAnthropicContent(message.Content)
			if err != nil {
				return nil, err
			}
			wire.Messages = append(wire.Messages, anthropicMessage{Role: string(message.Role), Content: content})
		default:
			return nil, fmt.Errorf("unsupported canonical role %q for Anthropic", message.Role)
		}
	}
	if len(systemBlocks) != 0 {
		system, err := encodeAnthropicContent(systemBlocks)
		if err != nil {
			return nil, err
		}
		wire.System = system
	}

	for _, tool := range request.Tools {
		wire.Tools = append(wire.Tools, anthropicTool{
			Name:        tool.Name,
			Description: tool.Description,
			InputSchema: CloneRaw(tool.InputSchema),
		})
	}

	var err error
	wire.ToolChoice, err = encodeAnthropicToolChoice(request.ToolChoice)
	if err != nil {
		return nil, err
	}
	wire.Thinking, err = encodeAnthropicThinking(request.Reasoning)
	if err != nil {
		return nil, err
	}
	wire.OutputConfig, err = encodeAnthropicOutputConfig(request.Reasoning, request.ResponseFormat)
	if err != nil {
		return nil, err
	}

	known, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode Anthropic Messages request: %w", err)
	}
	return MergeMetadata(known, request.Metadata)
}

func decodeAnthropicRole(role string) (llm.Role, error) {
	return DecodeRole(role, "Anthropic", anthropicRoles)
}

func decodeAnthropicContent(raw json.RawMessage) ([]llm.ContentBlock, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, err
		}
		return []llm.ContentBlock{llm.TextBlock{Text: text}}, nil
	}

	var blocks []anthropicContentBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, fmt.Errorf("decode Anthropic content: %w", err)
	}
	result := make([]llm.ContentBlock, 0, len(blocks))
	for _, block := range blocks {
		switch block.Type {
		case "text":
			result = append(result, llm.TextBlock{Text: block.Text})
		case "image":
			source, err := decodeAnthropicMediaSource(block.Source)
			if err != nil {
				return nil, err
			}
			result = append(result, llm.ImageBlock{Source: source})
		case "document":
			source, err := decodeAnthropicMediaSource(block.Source)
			if err != nil {
				return nil, err
			}
			result = append(result, llm.DocumentBlock{Source: source})
		case "tool_use":
			input := CloneRaw(block.Input)
			if len(input) == 0 {
				input = []byte(`{}`)
			}
			result = append(result, llm.ToolCallBlock{ID: block.ID, Name: block.Name, Arguments: input})
		case "tool_result":
			content, err := decodeAnthropicContent(block.Content)
			if err != nil {
				return nil, err
			}
			result = append(result, llm.ToolResultBlock{ToolCallID: block.ToolUseID, Content: content, IsError: block.IsError})
		case "thinking":
			result = append(result, llm.ReasoningBlock{Text: block.Thinking, Signature: block.Signature})
		case "redacted_thinking":
			result = append(result, llm.ReasoningBlock{RedactedData: block.Data})
		default:
			return nil, fmt.Errorf("unsupported Anthropic content type %q", block.Type)
		}
	}
	return result, nil
}

func encodeAnthropicContent(blocks []llm.ContentBlock) (json.RawMessage, error) {
	encoded := make([]any, 0, len(blocks))
	for _, block := range blocks {
		switch value := block.(type) {
		case llm.TextBlock:
			encoded = append(encoded, map[string]any{"type": "text", "text": value.Text})
		case llm.ImageBlock:
			source, err := encodeAnthropicMediaSource(value.Source)
			if err != nil {
				return nil, err
			}
			encoded = append(encoded, map[string]any{"type": "image", "source": source})
		case llm.DocumentBlock:
			source, err := encodeAnthropicMediaSource(value.Source)
			if err != nil {
				return nil, err
			}
			encoded = append(encoded, map[string]any{"type": "document", "source": source})
		case llm.ToolCallBlock:
			var input any
			if err := json.Unmarshal(value.Arguments, &input); err != nil {
				return nil, fmt.Errorf("decode canonical tool arguments: %w", err)
			}
			encoded = append(encoded, map[string]any{"type": "tool_use", "id": value.ID, "name": value.Name, "input": input})
		case llm.ToolResultBlock:
			content, err := encodeAnthropicContent(value.Content)
			if err != nil {
				return nil, err
			}
			var decoded any
			if err := json.Unmarshal(content, &decoded); err != nil {
				return nil, err
			}
			encoded = append(encoded, map[string]any{"type": "tool_result", "tool_use_id": value.ToolCallID, "content": decoded, "is_error": value.IsError})
		case llm.ReasoningBlock:
			if value.RedactedData != "" {
				encoded = append(encoded, map[string]any{"type": "redacted_thinking", "data": value.RedactedData})
				continue
			}
			item := map[string]any{"type": "thinking", "thinking": value.Text}
			if value.Signature != "" {
				item["signature"] = value.Signature
			}
			encoded = append(encoded, item)
		default:
			return nil, fmt.Errorf("unsupported canonical content block %T", block)
		}
	}
	return json.Marshal(encoded)
}

func decodeAnthropicMediaSource(raw json.RawMessage) (llm.MediaSource, error) {
	var source struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
		URL       string `json:"url"`
		FileID    string `json:"file_id"`
	}
	if err := json.Unmarshal(raw, &source); err != nil {
		return llm.MediaSource{}, fmt.Errorf("decode Anthropic media source: %w", err)
	}
	switch source.Type {
	case "base64":
		return llm.MediaSource{Type: llm.MediaSourceBase64, MediaType: source.MediaType, Data: source.Data}, nil
	case "url":
		return llm.MediaSource{Type: llm.MediaSourceURL, URL: source.URL}, nil
	case "file":
		return llm.MediaSource{Type: llm.MediaSourceFile, FileID: source.FileID}, nil
	default:
		return llm.MediaSource{}, fmt.Errorf("unsupported Anthropic media source %q", source.Type)
	}
}

func encodeAnthropicMediaSource(source llm.MediaSource) (map[string]any, error) {
	switch source.Type {
	case llm.MediaSourceBase64:
		return map[string]any{"type": "base64", "media_type": source.MediaType, "data": source.Data}, nil
	case llm.MediaSourceURL:
		return map[string]any{"type": "url", "url": source.URL}, nil
	case llm.MediaSourceFile:
		return map[string]any{"type": "file", "file_id": source.FileID}, nil
	default:
		return nil, fmt.Errorf("unsupported canonical media source %q", source.Type)
	}
}

func decodeAnthropicToolChoice(raw json.RawMessage) (*llm.ToolChoice, error) {
	var choice struct {
		Type                   string `json:"type"`
		Name                   string `json:"name"`
		DisableParallelToolUse bool   `json:"disable_parallel_tool_use"`
	}
	if err := json.Unmarshal(raw, &choice); err != nil {
		return nil, fmt.Errorf("decode Anthropic tool_choice: %w", err)
	}
	result := &llm.ToolChoice{DisableParallel: choice.DisableParallelToolUse}
	switch choice.Type {
	case "auto":
		result.Mode = llm.ToolChoiceAuto
	case "any":
		result.Mode = llm.ToolChoiceRequired
	case "none":
		result.Mode = llm.ToolChoiceNone
	case "tool":
		result.Mode = llm.ToolChoiceNamed
		result.Name = choice.Name
	default:
		return nil, fmt.Errorf("unsupported Anthropic tool_choice %q", choice.Type)
	}
	return result, nil
}

func encodeAnthropicToolChoice(choice *llm.ToolChoice) (json.RawMessage, error) {
	if choice == nil {
		return nil, nil
	}
	value := map[string]any{"disable_parallel_tool_use": choice.DisableParallel}
	switch choice.Mode {
	case llm.ToolChoiceAuto:
		value["type"] = "auto"
	case llm.ToolChoiceRequired:
		value["type"] = "any"
	case llm.ToolChoiceNone:
		value["type"] = "none"
	case llm.ToolChoiceNamed:
		value["type"] = "tool"
		value["name"] = choice.Name
	default:
		return nil, fmt.Errorf("unsupported canonical tool choice %q", choice.Mode)
	}
	return json.Marshal(value)
}

func decodeAnthropicThinking(raw json.RawMessage) (*llm.ReasoningConfig, error) {
	var thinking struct {
		Type         string `json:"type"`
		BudgetTokens int    `json:"budget_tokens"`
		Display      string `json:"display"`
	}
	if err := json.Unmarshal(raw, &thinking); err != nil {
		return nil, fmt.Errorf("decode Anthropic thinking: %w", err)
	}
	var metadata map[string]json.RawMessage
	if err := json.Unmarshal(raw, &metadata); err != nil {
		return nil, err
	}
	delete(metadata, "type")
	delete(metadata, "budget_tokens")
	delete(metadata, "display")
	reasoning := &llm.ReasoningConfig{
		Enabled:      thinking.Type != "disabled",
		Mode:         thinking.Type,
		BudgetTokens: thinking.BudgetTokens,
		Metadata:     metadata,
	}
	switch thinking.Display {
	case "summarized":
		reasoning.Summary = "auto"
	case "omitted":
		reasoning.Summary = "none"
	}
	return reasoning, nil
}

func encodeAnthropicThinking(reasoning *llm.ReasoningConfig) (json.RawMessage, error) {
	if reasoning == nil {
		return nil, nil
	}
	value := make(map[string]json.RawMessage, len(reasoning.Metadata)+3)
	for key, raw := range reasoning.Metadata {
		value[key] = CloneRaw(raw)
	}

	mode := reasoning.Mode
	if mode == "" {
		if reasoning.Enabled {
			mode = "enabled"
		} else {
			mode = "disabled"
		}
	}
	if mode != "enabled" && mode != "adaptive" && mode != "disabled" {
		return nil, fmt.Errorf("unsupported Anthropic thinking mode %q", mode)
	}
	encodedMode, _ := json.Marshal(mode)
	value["type"] = encodedMode
	if mode == "enabled" && reasoning.BudgetTokens > 0 {
		budget, _ := json.Marshal(reasoning.BudgetTokens)
		value["budget_tokens"] = budget
	}
	if mode != "disabled" {
		var display string
		switch reasoning.Summary {
		case "":
		case "none":
			display = "omitted"
		case "auto", "concise", "detailed":
			display = "summarized"
		default:
			return nil, fmt.Errorf("unsupported Anthropic reasoning summary %q", reasoning.Summary)
		}
		if display != "" {
			encodedDisplay, _ := json.Marshal(display)
			value["display"] = encodedDisplay
		}
	}
	return json.Marshal(value)
}

func decodeAnthropicOutputConfig(raw json.RawMessage) (string, *llm.ResponseFormat, json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return "", nil, nil, fmt.Errorf("decode Anthropic output_config: %w", err)
	}
	var effort string
	if value, ok := object["effort"]; ok {
		if err := json.Unmarshal(value, &effort); err != nil {
			return "", nil, nil, fmt.Errorf("decode Anthropic output_config.effort: %w", err)
		}
		delete(object, "effort")
	}
	var format *llm.ResponseFormat
	if value, ok := object["format"]; ok {
		var wire struct {
			Type   string          `json:"type"`
			Schema json.RawMessage `json:"schema"`
		}
		if err := json.Unmarshal(value, &wire); err != nil {
			return "", nil, nil, fmt.Errorf("decode Anthropic output_config.format: %w", err)
		}
		if wire.Type != "json_schema" {
			return "", nil, nil, fmt.Errorf("unsupported Anthropic output format %q", wire.Type)
		}
		format = &llm.ResponseFormat{JSONSchema: CloneRaw(wire.Schema), Strict: true}
		delete(object, "format")
	}
	if len(object) == 0 {
		return effort, format, nil, nil
	}
	extras, err := json.Marshal(object)
	if err != nil {
		return "", nil, nil, err
	}
	return effort, format, extras, nil
}

func encodeAnthropicOutputConfig(reasoning *llm.ReasoningConfig, format *llm.ResponseFormat) (json.RawMessage, error) {
	value := make(map[string]any, 2)
	if reasoning != nil && reasoning.Effort != "" {
		switch reasoning.Effort {
		case "low", "medium", "high", "xhigh", "max":
		default:
			return nil, fmt.Errorf("unsupported Anthropic effort %q", reasoning.Effort)
		}
		value["effort"] = reasoning.Effort
	}
	if format != nil {
		value["format"] = map[string]any{"type": "json_schema", "schema": json.RawMessage(format.JSONSchema)}
	}
	if len(value) == 0 {
		return nil, nil
	}
	return json.Marshal(value)
}

func anthropicRequestModel(r *http.Request) string {
	return PeekModel(r, "")
}
