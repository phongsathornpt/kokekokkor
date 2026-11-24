package handler

// gemini.handler.go — Gemini surface by endpoint: entrypoint dispatch, generateContent->openai/anthropic, codecs, live, proxy.
import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

// gemini.handler.go groups the Gemini entrypoint by endpoint name:
// ServeHTTP dispatch (gemini_handler.go), :generateContent/:streamGenerateContent
// -> OpenAI upstream and -> Anthropic upstream, plus Gemini native proxy.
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
	plan, err := h.router.Resolve(r.Context(), provider.Request{Protocol: provider.ProtocolGemini, Operation: r.URL.Path, Model: model})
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
		StripHeaders:    []string{"Authorization", "X-Goog-Api-Key", "X-Kokekokkor-Provider"},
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

type LiveAudioChunk struct {
	MediaType string
	Data      string
}

type LiveServerContent struct {
	Text               []string
	Audio              []LiveAudioChunk
	GenerationComplete bool
	TurnComplete       bool
	Interrupted        bool
	Metadata           map[string]json.RawMessage
}

type LiveServerMessage struct {
	SetupComplete           bool
	ServerContent           *LiveServerContent
	Usage                   *llm.Usage
	ToolCall                json.RawMessage
	ToolCallCancellation    json.RawMessage
	GoAway                  json.RawMessage
	SessionResumptionUpdate json.RawMessage
	Metadata                map[string]json.RawMessage
}

type liveServerEnvelope struct {
	SetupComplete           json.RawMessage `json:"setupComplete"`
	ServerContent           json.RawMessage `json:"serverContent"`
	UsageMetadata           json.RawMessage `json:"usageMetadata"`
	ToolCall                json.RawMessage `json:"toolCall"`
	ToolCallCancellation    json.RawMessage `json:"toolCallCancellation"`
	GoAway                  json.RawMessage `json:"goAway"`
	SessionResumptionUpdate json.RawMessage `json:"sessionResumptionUpdate"`
}

type liveServerContentEnvelope struct {
	ModelTurn          liveContent `json:"modelTurn"`
	GenerationComplete bool        `json:"generationComplete"`
	TurnComplete       bool        `json:"turnComplete"`
	Interrupted        bool        `json:"interrupted"`
}

type liveContent struct {
	Parts []livePart `json:"parts"`
}

type livePart struct {
	Text       *string         `json:"text"`
	InlineData *liveInlineData `json:"inlineData"`
}

type liveInlineData struct {
	MediaType string `json:"mimeType"`
	Data      string `json:"data"`
}

type liveUsage struct {
	PromptTokenCount        int64 `json:"promptTokenCount"`
	ResponseTokenCount      int64 `json:"responseTokenCount"`
	ThoughtsTokenCount      int64 `json:"thoughtsTokenCount"`
	CachedContentTokenCount int64 `json:"cachedContentTokenCount"`
}

func DecodeLiveServerMessage(data []byte) (LiveServerMessage, error) {
	var wire liveServerEnvelope
	if err := json.Unmarshal(data, &wire); err != nil {
		return LiveServerMessage{}, fmt.Errorf("decode Gemini Live server message: %w", err)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return LiveServerMessage{}, fmt.Errorf("decode Gemini Live server message fields: %w", err)
	}

	message := LiveServerMessage{}
	messageTypeCount := 0
	if len(wire.SetupComplete) != 0 {
		message.SetupComplete = true
		messageTypeCount++
		delete(fields, "setupComplete")
	}
	if len(wire.ServerContent) != 0 {
		content, err := decodeLiveServerContent(wire.ServerContent)
		if err != nil {
			return LiveServerMessage{}, err
		}
		message.ServerContent = &content
		messageTypeCount++
		delete(fields, "serverContent")
	}
	if len(wire.ToolCall) != 0 {
		message.ToolCall = cloneRawMessage(wire.ToolCall)
		messageTypeCount++
		delete(fields, "toolCall")
	}
	if len(wire.ToolCallCancellation) != 0 {
		message.ToolCallCancellation = cloneRawMessage(wire.ToolCallCancellation)
		messageTypeCount++
		delete(fields, "toolCallCancellation")
	}
	if len(wire.GoAway) != 0 {
		message.GoAway = cloneRawMessage(wire.GoAway)
		messageTypeCount++
		delete(fields, "goAway")
	}
	if len(wire.SessionResumptionUpdate) != 0 {
		message.SessionResumptionUpdate = cloneRawMessage(wire.SessionResumptionUpdate)
		messageTypeCount++
		delete(fields, "sessionResumptionUpdate")
	}
	if messageTypeCount > 1 {
		return LiveServerMessage{}, fmt.Errorf("decode Gemini Live server message: multiple messageType fields")
	}

	if len(wire.UsageMetadata) != 0 {
		usage, err := decodeLiveUsage(wire.UsageMetadata)
		if err != nil {
			return LiveServerMessage{}, err
		}
		message.Usage = &usage
		delete(fields, "usageMetadata")
	}
	if len(fields) != 0 {
		message.Metadata = fields
	}
	return message, nil
}

func decodeLiveServerContent(data json.RawMessage) (LiveServerContent, error) {
	var wire liveServerContentEnvelope
	if err := json.Unmarshal(data, &wire); err != nil {
		return LiveServerContent{}, fmt.Errorf("decode Gemini Live server content: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return LiveServerContent{}, fmt.Errorf("decode Gemini Live server content fields: %w", err)
	}
	delete(fields, "modelTurn")
	delete(fields, "generationComplete")
	delete(fields, "turnComplete")
	delete(fields, "interrupted")

	content := LiveServerContent{
		GenerationComplete: wire.GenerationComplete,
		TurnComplete:       wire.TurnComplete,
		Interrupted:        wire.Interrupted,
	}
	for _, part := range wire.ModelTurn.Parts {
		if part.Text != nil {
			content.Text = append(content.Text, *part.Text)
		}
		if part.InlineData != nil {
			if part.InlineData.MediaType == "" || part.InlineData.Data == "" {
				return LiveServerContent{}, fmt.Errorf("decode Gemini Live inline data: missing mimeType or data")
			}
			content.Audio = append(content.Audio, LiveAudioChunk{
				MediaType: part.InlineData.MediaType,
				Data:      part.InlineData.Data,
			})
		}
	}
	if len(fields) != 0 {
		content.Metadata = fields
	}
	return content, nil
}

func decodeLiveUsage(data json.RawMessage) (llm.Usage, error) {
	var wire liveUsage
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Usage{}, fmt.Errorf("decode Gemini Live usage: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return llm.Usage{}, fmt.Errorf("decode Gemini Live usage fields: %w", err)
	}
	delete(fields, "promptTokenCount")
	delete(fields, "responseTokenCount")
	delete(fields, "thoughtsTokenCount")
	delete(fields, "cachedContentTokenCount")
	usage := llm.Usage{
		InputTokens:     wire.PromptTokenCount,
		OutputTokens:    wire.ResponseTokenCount,
		ReasoningTokens: wire.ThoughtsTokenCount,
		CacheReadTokens: wire.CachedContentTokenCount,
	}
	if len(fields) != 0 {
		usage.Metadata = fields
	}
	return usage, nil
}

func cloneRawMessage(value json.RawMessage) json.RawMessage {
	if len(value) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), value...)
}

func decodeGeminiParts(parts []geminiPart, messageIndex int, callNames map[string]string) ([]llm.ContentBlock, map[string]json.RawMessage, error) {
	blocks := make([]llm.ContentBlock, 0, len(parts))
	var metadata map[string]json.RawMessage
	for i, part := range parts {
		if part.Text != nil {
			if part.Thought {
				blocks = append(blocks, llm.ReasoningBlock{Text: *part.Text, Signature: part.ThoughtSignature})
			} else {
				blocks = append(blocks, llm.TextBlock{Text: *part.Text})
			}
			continue
		}
		if part.InlineData != nil {
			source := llm.MediaSource{Type: llm.MediaSourceBase64, MediaType: part.InlineData.MIMEType, Data: part.InlineData.Data}
			if strings.HasPrefix(part.InlineData.MIMEType, "image/") {
				blocks = append(blocks, llm.ImageBlock{Source: source})
			} else {
				blocks = append(blocks, llm.DocumentBlock{Source: source})
			}
			continue
		}
		if part.FileData != nil {
			source := llm.MediaSource{Type: llm.MediaSourceURL, URL: part.FileData.FileURI, MediaType: part.FileData.MIMEType}
			if strings.HasPrefix(part.FileData.MIMEType, "image/") {
				blocks = append(blocks, llm.ImageBlock{Source: source})
			} else {
				blocks = append(blocks, llm.DocumentBlock{Source: source})
			}
			continue
		}
		if part.FunctionCall != nil {
			id := part.FunctionCall.ID
			if id == "" {
				id = fmt.Sprintf("gemini_call_%d_%d", messageIndex, i)
			}
			args := part.FunctionCall.Args
			if len(args) == 0 {
				args = json.RawMessage(`{}`)
			}
			if !isJSONObject(args) {
				return nil, nil, fmt.Errorf("Gemini function call %q args must be a JSON object", part.FunctionCall.Name)
			}
			blocks = append(blocks, llm.ToolCallBlock{ID: id, Name: part.FunctionCall.Name, Arguments: append(json.RawMessage(nil), args...)})
			if callNames != nil {
				callNames[part.FunctionCall.Name] = id
			}
			continue
		}
		if part.FunctionResponse != nil {
			id := part.FunctionResponse.ID
			if id == "" && callNames != nil {
				id = callNames[part.FunctionResponse.Name]
			}
			if id == "" {
				return nil, nil, fmt.Errorf("Gemini function response %q has no call id and no matching prior call", part.FunctionResponse.Name)
			}
			text, isError, err := decodeToolResultResponse(part.FunctionResponse.Response)
			if err != nil {
				return nil, nil, fmt.Errorf("Gemini function response %q: %w", part.FunctionResponse.Name, err)
			}
			blocks = append(blocks, llm.ToolResultBlock{ToolCallID: id, Content: []llm.ContentBlock{llm.TextBlock{Text: text}}, IsError: isError})
			continue
		}

		raw, _ := json.Marshal(part)
		metadata = PutMetadata(metadata, fmt.Sprintf("gemini.part.%d", i), raw)
	}
	return blocks, metadata, nil
}

func encodeGeminiParts(blocks []llm.ContentBlock, callNames map[string]string) ([]geminiPart, error) {
	parts := make([]geminiPart, 0, len(blocks))
	for _, block := range blocks {
		switch value := block.(type) {
		case llm.TextBlock:
			text := value.Text
			parts = append(parts, geminiPart{Text: &text})
		case llm.ImageBlock:
			switch value.Source.Type {
			case llm.MediaSourceBase64:
				parts = append(parts, geminiPart{InlineData: &geminiBlob{MIMEType: value.Source.MediaType, Data: value.Source.Data}})
			case llm.MediaSourceURL:
				parts = append(parts, geminiPart{FileData: &geminiFileData{MIMEType: value.Source.MediaType, FileURI: value.Source.URL}})
			default:
				return nil, fmt.Errorf("image source %q cannot be encoded for Gemini", value.Source.Type)
			}
		case llm.DocumentBlock:
			switch value.Source.Type {
			case llm.MediaSourceBase64:
				parts = append(parts, geminiPart{InlineData: &geminiBlob{MIMEType: value.Source.MediaType, Data: value.Source.Data}})
			case llm.MediaSourceURL:
				parts = append(parts, geminiPart{FileData: &geminiFileData{MIMEType: value.Source.MediaType, FileURI: value.Source.URL}})
			default:
				return nil, fmt.Errorf("document source %q cannot be encoded for Gemini", value.Source.Type)
			}
		case llm.ToolCallBlock:
			if !isJSONObject(value.Arguments) {
				return nil, fmt.Errorf("tool call %q arguments must be a JSON object for Gemini", value.Name)
			}
			parts = append(parts, geminiPart{FunctionCall: &geminiFunctionCall{ID: value.ID, Name: value.Name, Args: append(json.RawMessage(nil), value.Arguments...)}})
			if callNames != nil {
				callNames[value.ID] = value.Name
			}
		case llm.ToolResultBlock:
			name := ""
			if callNames != nil {
				name = callNames[value.ToolCallID]
			}
			if name == "" {
				return nil, fmt.Errorf("tool result %q has no matching tool-call name for Gemini", value.ToolCallID)
			}
			response, err := encodeToolResultResponse(value)
			if err != nil {
				return nil, err
			}
			parts = append(parts, geminiPart{FunctionResponse: &geminiFunctionResponse{ID: value.ToolCallID, Name: name, Response: response}})
		case llm.ReasoningBlock:
			text := value.Text
			parts = append(parts, geminiPart{Text: &text, Thought: true, ThoughtSignature: value.Signature})
		default:
			return nil, fmt.Errorf("content block %T cannot be encoded for Gemini", block)
		}
	}
	return parts, nil
}

func encodeToolResultResponse(result llm.ToolResultBlock) (json.RawMessage, error) {
	if len(result.Content) != 1 {
		return nil, fmt.Errorf("tool result %q must contain exactly one text block for Gemini", result.ToolCallID)
	}
	text, ok := result.Content[0].(llm.TextBlock)
	if !ok {
		return nil, fmt.Errorf("tool result %q must contain text for Gemini", result.ToolCallID)
	}
	if result.IsError {
		encoded, err := json.Marshal(map[string]string{"error": text.Text})
		if err != nil {
			return nil, err
		}
		return encoded, nil
	}
	raw := json.RawMessage(text.Text)
	if isJSONObject(raw) {
		return append(json.RawMessage(nil), raw...), nil
	}
	encoded, err := json.Marshal(map[string]string{"output": text.Text})
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

func decodeToolResultResponse(raw json.RawMessage) (string, bool, error) {
	if len(raw) == 0 {
		return "{}", false, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return "", false, err
	}
	if errorValue, ok := object["error"]; ok {
		if len(object) == 1 {
			var text string
			if json.Unmarshal(errorValue, &text) == nil {
				return text, true, nil
			}
		}
		encoded, err := compactJSON(raw)
		return encoded, true, err
	}
	encoded, err := compactJSON(raw)
	return encoded, false, err
}

func isJSONObject(raw json.RawMessage) bool {
	if len(raw) == 0 || !json.Valid(raw) {
		return false
	}
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && object != nil
}

func compactJSON(raw json.RawMessage) (string, error) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

type generateContentRequest struct {
	Contents          []geminiContent         `json:"contents"`
	Tools             []geminiTool            `json:"tools,omitempty"`
	ToolConfig        *geminiToolConfig       `json:"toolConfig,omitempty"`
	SystemInstruction *geminiContent          `json:"systemInstruction,omitempty"`
	GenerationConfig  *geminiGenerationConfig `json:"generationConfig,omitempty"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text             *string                 `json:"text,omitempty"`
	InlineData       *geminiBlob             `json:"inlineData,omitempty"`
	FileData         *geminiFileData         `json:"fileData,omitempty"`
	FunctionCall     *geminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *geminiFunctionResponse `json:"functionResponse,omitempty"`
	Thought          bool                    `json:"thought,omitempty"`
	ThoughtSignature string                  `json:"thoughtSignature,omitempty"`
}

type geminiBlob struct {
	MIMEType string `json:"mimeType"`
	Data     string `json:"data"`
}

type geminiFileData struct {
	MIMEType string `json:"mimeType,omitempty"`
	FileURI  string `json:"fileUri"`
}

type geminiFunctionCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type geminiFunctionResponse struct {
	ID       string          `json:"id,omitempty"`
	Name     string          `json:"name"`
	Response json.RawMessage `json:"response"`
}

type geminiTool struct {
	FunctionDeclarations []geminiFunctionDeclaration `json:"functionDeclarations,omitempty"`
	GoogleSearch         json.RawMessage             `json:"googleSearch,omitempty"`
}
type geminiFunctionDeclaration struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type geminiToolConfig struct {
	FunctionCallingConfig *geminiFunctionCallingConfig `json:"functionCallingConfig,omitempty"`
}

type geminiFunctionCallingConfig struct {
	Mode                 string   `json:"mode,omitempty"`
	AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
}

type geminiGenerationConfig struct {
	MaxOutputTokens *int                  `json:"maxOutputTokens,omitempty"`
	Temperature     *float64              `json:"temperature,omitempty"`
	TopP            *float64              `json:"topP,omitempty"`
	StopSequences   []string              `json:"stopSequences,omitempty"`
	ThinkingConfig  *geminiThinkingConfig `json:"thinkingConfig,omitempty"`
	ResponseFormat  json.RawMessage       `json:"responseFormat,omitempty"`
}

type geminiThinkingConfig struct {
	IncludeThoughts *bool  `json:"includeThoughts,omitempty"`
	ThinkingBudget  *int   `json:"thinkingBudget,omitempty"`
	ThinkingLevel   string `json:"thinkingLevel,omitempty"`
}

type generateContentResponse struct {
	Candidates    []geminiCandidate    `json:"candidates"`
	UsageMetadata *geminiUsageMetadata `json:"usageMetadata,omitempty"`
	ModelVersion  string               `json:"modelVersion,omitempty"`
	ResponseID    string               `json:"responseId,omitempty"`
}

type geminiCandidate struct {
	Content      geminiContent `json:"content"`
	FinishReason string        `json:"finishReason,omitempty"`
}

type geminiUsageMetadata struct {
	PromptTokenCount        int64 `json:"promptTokenCount,omitempty"`
	CandidatesTokenCount    int64 `json:"candidatesTokenCount,omitempty"`
	CachedContentTokenCount int64 `json:"cachedContentTokenCount,omitempty"`
	ThoughtsTokenCount      int64 `json:"thoughtsTokenCount,omitempty"`
	TotalTokenCount         int64 `json:"totalTokenCount,omitempty"`
}

var (
	errLiveSetupRequired = errors.New("Gemini Live setup must be sent before content")
	errLiveSetupAlready  = errors.New("Gemini Live setup is immutable after the first message")
)

const defaultRealtimeInputAudioMediaType = "audio/pcm;rate=24000"

// LiveClientEncoder converts the canonical text/function/audio realtime subset
// into Gemini Live client messages while enforcing session ordering rules.
type LiveClientEncoder struct {
	model               string
	inputAudioMediaType string
	setupSent           bool
	contentSent         bool
}

func NewLiveClientEncoder(model string) *LiveClientEncoder {
	return &LiveClientEncoder{model: model}
}

func (e *LiveClientEncoder) Encode(event llm.RealtimeEvent) ([]byte, error) {
	switch event.Type {
	case llm.RealtimeEventSessionStart, llm.RealtimeEventSessionUpdate:
		return e.encodeSetup(event)
	case llm.RealtimeEventItemCreate:
		if event.ToolResult != nil {
			return e.encodeToolResult(event.ToolResult)
		}
		return e.encodeMessage(event)
	case llm.RealtimeEventInputAudioAppend:
		return e.encodeAudioAppend(event.Audio)
	case llm.RealtimeEventInputAudioCommit:
		return e.encodeAudioCommit()
	case llm.RealtimeEventResponseCreate:
		return e.encodeTurnComplete()
	default:
		return nil, fmt.Errorf("Gemini Live client encoder: unsupported realtime event %q", event.Type)
	}
}

func (e *LiveClientEncoder) encodeSetup(event llm.RealtimeEvent) ([]byte, error) {
	if e.setupSent || e.contentSent {
		return nil, errLiveSetupAlready
	}
	if event.SessionConfig == nil {
		return nil, errors.New("Gemini Live setup requires canonical session configuration")
	}
	config := event.SessionConfig
	if len(config.Metadata) != 0 {
		return nil, errors.New("Gemini Live setup cannot encode provider-specific session metadata")
	}
	if len(config.OutputModalities) != 1 || (config.OutputModalities[0] != "text" && config.OutputModalities[0] != "audio") {
		return nil, errors.New("Gemini Live encoder requires exactly one text or audio output modality")
	}

	model := strings.TrimSpace(e.model)
	if model == "" {
		model = strings.TrimSpace(config.Model)
	}
	if model == "" {
		return nil, errors.New("Gemini Live setup requires a model")
	}
	if !strings.HasPrefix(model, "models/") {
		model = "models/" + model
	}

	modality := "TEXT"
	if config.OutputModalities[0] == "audio" {
		modality = "AUDIO"
	}
	setup := map[string]any{
		"model":              model,
		"responseModalities": []string{modality},
	}
	if config.Instructions != "" {
		setup["systemInstruction"] = map[string]any{
			"parts": []map[string]string{{"text": config.Instructions}},
		}
	}
	if len(config.Tools) != 0 {
		declarations := make([]map[string]any, 0, len(config.Tools))
		for _, tool := range config.Tools {
			if tool.Name == "" || len(tool.InputSchema) == 0 || !json.Valid(tool.InputSchema) {
				return nil, errors.New("Gemini Live function tool requires a name and valid JSON schema")
			}
			declaration := map[string]any{
				"name":       tool.Name,
				"parameters": json.RawMessage(tool.InputSchema),
			}
			if tool.Description != "" {
				declaration["description"] = tool.Description
			}
			declarations = append(declarations, declaration)
		}
		setup["tools"] = []map[string]any{{"functionDeclarations": declarations}}
	}
	if config.ToolChoice != nil {
		functionConfig := map[string]any{}
		switch config.ToolChoice.Mode {
		case llm.ToolChoiceAuto:
			functionConfig["mode"] = "AUTO"
		case llm.ToolChoiceRequired:
			functionConfig["mode"] = "ANY"
		case llm.ToolChoiceNone:
			functionConfig["mode"] = "NONE"
		case llm.ToolChoiceNamed:
			functionConfig["mode"] = "ANY"
			functionConfig["allowedFunctionNames"] = []string{config.ToolChoice.Name}
		default:
			return nil, fmt.Errorf("Gemini Live setup: unsupported tool choice %q", config.ToolChoice.Mode)
		}
		setup["toolConfig"] = map[string]any{"functionCallingConfig": functionConfig}
	}

	payload, err := json.Marshal(map[string]any{"setup": setup})
	if err != nil {
		return nil, fmt.Errorf("encode Gemini Live setup: %w", err)
	}
	e.inputAudioMediaType = config.InputAudioMediaType
	if e.inputAudioMediaType == "" {
		e.inputAudioMediaType = defaultRealtimeInputAudioMediaType
	}
	e.setupSent = true
	return payload, nil
}

func (e *LiveClientEncoder) encodeMessage(event llm.RealtimeEvent) ([]byte, error) {
	if !e.setupSent {
		return nil, errLiveSetupRequired
	}
	if event.Message == nil {
		return nil, errors.New("Gemini Live client content requires a canonical message")
	}
	if len(event.Message.Metadata) != 0 {
		return nil, errors.New("Gemini Live client content cannot encode provider-specific message metadata")
	}

	role := ""
	switch event.Message.Role {
	case llm.RoleUser:
		role = "user"
	case llm.RoleAssistant:
		role = "model"
	default:
		return nil, fmt.Errorf("Gemini Live client content: unsupported role %q", event.Message.Role)
	}

	parts := make([]map[string]string, 0, len(event.Message.Content))
	for _, block := range event.Message.Content {
		text, ok := block.(llm.TextBlock)
		if !ok {
			return nil, fmt.Errorf("Gemini Live client content: unsupported content block %T", block)
		}
		parts = append(parts, map[string]string{"text": text.Text})
	}
	if len(parts) == 0 {
		return nil, errors.New("Gemini Live client content requires at least one text part")
	}

	payload, err := json.Marshal(map[string]any{
		"clientContent": map[string]any{
			"turns":        []map[string]any{{"role": role, "parts": parts}},
			"turnComplete": false,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("encode Gemini Live client content: %w", err)
	}
	e.contentSent = true
	return payload, nil
}

func (e *LiveClientEncoder) encodeAudioAppend(audio string) ([]byte, error) {
	if !e.setupSent {
		return nil, errLiveSetupRequired
	}
	if audio == "" {
		return nil, errors.New("Gemini Live audio input is empty")
	}
	payload, err := json.Marshal(map[string]any{
		"realtimeInput": map[string]any{
			"audio": map[string]any{
				"data":     audio,
				"mimeType": e.inputAudioMediaType,
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("encode Gemini Live audio input: %w", err)
	}
	e.contentSent = true
	return payload, nil
}

func (e *LiveClientEncoder) encodeAudioCommit() ([]byte, error) {
	if !e.setupSent {
		return nil, errLiveSetupRequired
	}
	payload, err := json.Marshal(map[string]any{
		"realtimeInput": map[string]any{"audioStreamEnd": true},
	})
	if err != nil {
		return nil, fmt.Errorf("encode Gemini Live audio stream end: %w", err)
	}
	return payload, nil
}

func (e *LiveClientEncoder) encodeToolResult(result *llm.ToolResultBlock) ([]byte, error) {
	if !e.setupSent {
		return nil, errLiveSetupRequired
	}
	if result == nil || result.ToolCallID == "" || result.Name == "" {
		return nil, errors.New("Gemini Live tool response requires call id and function name")
	}
	if len(result.Content) != 1 {
		return nil, errors.New("Gemini Live tool response requires one text result")
	}
	text, ok := result.Content[0].(llm.TextBlock)
	if !ok {
		return nil, fmt.Errorf("Gemini Live tool response: unsupported content block %T", result.Content[0])
	}

	response := map[string]any{"output": text.Text}
	var decoded any
	if json.Unmarshal([]byte(text.Text), &decoded) == nil {
		if object, ok := decoded.(map[string]any); ok {
			response = object
		} else {
			response = map[string]any{"output": decoded}
		}
	}
	if result.IsError {
		response = map[string]any{"error": text.Text}
	}

	payload, err := json.Marshal(map[string]any{
		"toolResponse": map[string]any{
			"functionResponses": []map[string]any{{
				"id": result.ToolCallID, "name": result.Name, "response": response,
			}},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("encode Gemini Live tool response: %w", err)
	}
	e.contentSent = true
	return payload, nil
}

func (e *LiveClientEncoder) encodeTurnComplete() ([]byte, error) {
	if !e.setupSent {
		return nil, errLiveSetupRequired
	}
	payload, err := json.Marshal(map[string]any{
		"clientContent": map[string]any{"turnComplete": true},
	})
	if err != nil {
		return nil, fmt.Errorf("encode Gemini Live turn completion: %w", err)
	}
	e.contentSent = true
	return payload, nil
}

const geminiLiveOutputAudioMediaType = "audio/pcm;rate=24000"

// LiveStreamDecoder converts the portable text/function/audio subset of Gemini
// Live server messages into canonical stream events.
type LiveStreamDecoder struct {
	model        string
	responseOpen bool
	contentOpen  bool
	contentKind  string
}

type liveToolCallEnvelope struct {
	FunctionCalls []struct {
		ID   string          `json:"id"`
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"functionCalls"`
}

func NewLiveStreamDecoder(model string) *LiveStreamDecoder {
	return &LiveStreamDecoder{model: model}
}

func (d *LiveStreamDecoder) Decode(message LiveServerMessage) ([]llm.StreamEvent, error) {
	if len(message.Metadata) != 0 {
		return nil, errors.New("Gemini Live server message contains provider-specific metadata")
	}
	if len(message.ToolCallCancellation) != 0 {
		return nil, errors.New("Gemini Live tool-call cancellation has no portable OpenAI Realtime mapping")
	}
	if len(message.GoAway) != 0 || len(message.SessionResumptionUpdate) != 0 || message.SetupComplete {
		if message.ServerContent == nil && message.Usage == nil && len(message.ToolCall) == 0 {
			return nil, nil
		}
	}
	if message.ServerContent != nil && len(message.ServerContent.Metadata) != 0 {
		return nil, errors.New("Gemini Live server content contains provider-specific metadata")
	}
	if message.Usage != nil && len(message.Usage.Metadata) != 0 {
		return nil, errors.New("Gemini Live usage contains provider-specific metadata")
	}

	var events []llm.StreamEvent
	content := message.ServerContent
	if content != nil && len(content.Text) != 0 && len(content.Audio) != 0 {
		return nil, errors.New("Gemini Live mixed text/audio output is not portable to OpenAI Realtime")
	}
	if content != nil && (len(content.Text) != 0 || len(content.Audio) != 0 || content.GenerationComplete || content.TurnComplete || content.Interrupted) {
		if !d.responseOpen {
			events = append(events, llm.StreamEvent{Type: llm.StreamEventResponseStart, Model: d.model})
			d.responseOpen = true
		}
		if len(content.Text) != 0 {
			if d.contentOpen && d.contentKind != "text" {
				return nil, errors.New("Gemini Live changed output modality mid-content")
			}
			if !d.contentOpen {
				events = append(events, llm.StreamEvent{Type: llm.StreamEventContentStart, Index: 0, Block: llm.TextBlock{}})
				d.contentOpen = true
				d.contentKind = "text"
			}
			for _, text := range content.Text {
				events = append(events, llm.StreamEvent{Type: llm.StreamEventTextDelta, Index: 0, TextDelta: text})
			}
		}
		if len(content.Audio) != 0 {
			if d.contentOpen && d.contentKind != "audio" {
				return nil, errors.New("Gemini Live changed output modality mid-content")
			}
			if !d.contentOpen {
				events = append(events, llm.StreamEvent{Type: llm.StreamEventContentStart, Index: 0, Block: llm.AudioBlock{MediaType: geminiLiveOutputAudioMediaType}})
				d.contentOpen = true
				d.contentKind = "audio"
			}
			for _, audio := range content.Audio {
				if audio.MediaType != geminiLiveOutputAudioMediaType {
					return nil, fmt.Errorf("Gemini Live audio output has unsupported MIME type %q", audio.MediaType)
				}
				if _, err := base64.StdEncoding.DecodeString(audio.Data); err != nil {
					return nil, fmt.Errorf("Gemini Live audio output is not valid base64: %w", err)
				}
				events = append(events, llm.StreamEvent{Type: llm.StreamEventAudioDelta, Index: 0, AudioDelta: audio.Data, AudioMediaType: audio.MediaType})
			}
		}
	}

	if len(message.ToolCall) != 0 {
		if d.contentOpen {
			return nil, errors.New("Gemini Live tool call arrived while content was open")
		}
		toolEvents, err := d.decodeToolCalls(message.ToolCall)
		if err != nil {
			return nil, err
		}
		events = append(events, toolEvents...)
	}

	if message.Usage != nil {
		if !d.responseOpen {
			events = append(events, llm.StreamEvent{Type: llm.StreamEventResponseStart, Model: d.model})
			d.responseOpen = true
		}
		usage := *message.Usage
		events = append(events, llm.StreamEvent{Type: llm.StreamEventUsage, Usage: &usage})
	}

	if content != nil && (content.TurnComplete || content.Interrupted) {
		if d.contentOpen {
			events = append(events, llm.StreamEvent{Type: llm.StreamEventContentStop, Index: 0})
			d.contentOpen = false
			d.contentKind = ""
		}
		stopReason := llm.StopReasonEndTurn
		if content.Interrupted {
			stopReason = llm.StopReasonUnknown
		}
		events = append(events, llm.StreamEvent{Type: llm.StreamEventResponseStop, StopReason: stopReason})
		d.responseOpen = false
	}

	if content == nil && message.Usage == nil && len(message.ToolCall) == 0 && len(events) == 0 {
		return nil, fmt.Errorf("Gemini Live server message has no portable realtime content")
	}
	return events, nil
}

func (d *LiveStreamDecoder) decodeToolCalls(data json.RawMessage) ([]llm.StreamEvent, error) {
	var wire liveToolCallEnvelope
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, fmt.Errorf("decode Gemini Live tool call: %w", err)
	}
	if len(wire.FunctionCalls) == 0 {
		return nil, errors.New("Gemini Live tool call contains no function calls")
	}
	var events []llm.StreamEvent
	if !d.responseOpen {
		events = append(events, llm.StreamEvent{Type: llm.StreamEventResponseStart, Model: d.model})
		d.responseOpen = true
	}
	for index, call := range wire.FunctionCalls {
		if call.ID == "" || call.Name == "" {
			return nil, errors.New("Gemini Live function call is missing id or name")
		}
		args := call.Args
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		if !json.Valid(args) {
			return nil, fmt.Errorf("Gemini Live function call %q has invalid arguments", call.Name)
		}
		events = append(events,
			llm.StreamEvent{Type: llm.StreamEventToolCallStart, Index: index, Block: llm.ToolCallBlock{ID: call.ID, Name: call.Name, Arguments: json.RawMessage(`{}`)}},
			llm.StreamEvent{Type: llm.StreamEventToolCallDelta, Index: index, ToolCallDelta: &llm.ToolCallDelta{ID: call.ID, Name: call.Name, ArgumentsDelta: string(args)}},
			llm.StreamEvent{Type: llm.StreamEventContentStop, Index: index},
		)
	}
	events = append(events, llm.StreamEvent{Type: llm.StreamEventResponseStop, StopReason: llm.StopReasonToolUse})
	d.responseOpen = false
	return events, nil
}

func DecodeGenerateContentResponse(data []byte) (llm.Response, error) {
	var wire generateContentResponse
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Response{}, fmt.Errorf("decode Gemini generateContent response: %w", err)
	}
	var topObject map[string]json.RawMessage
	if err := json.Unmarshal(data, &topObject); err != nil {
		return llm.Response{}, err
	}
	metadata, err := MetadataFromObject(topObject,
		[]string{"candidates", "usageMetadata", "modelVersion", "responseId"},
		map[string][]string{
			"usageMetadata": {"promptTokenCount", "candidatesTokenCount", "cachedContentTokenCount", "thoughtsTokenCount", "totalTokenCount"},
		})
	if err != nil {
		return llm.Response{}, err
	}
	if len(wire.Candidates) != 1 {
		return llm.Response{}, fmt.Errorf("Gemini response has %d candidates; cross-protocol translation requires exactly one", len(wire.Candidates))
	}
	candidate := wire.Candidates[0]
	var envelope struct {
		Candidates []json.RawMessage `json:"candidates"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return llm.Response{}, fmt.Errorf("decode Gemini candidate metadata: %w", err)
	}
	var candidateMetadata map[string]json.RawMessage
	if len(envelope.Candidates) == 1 {
		candidateMetadata, err = TopLevelMetadata(envelope.Candidates[0], "content", "finishReason")
		if err != nil {
			return llm.Response{}, err
		}
	}
	content, partMetadata, err := decodeGeminiParts(candidate.Content.Parts, 0, make(map[string]string))
	if err != nil {
		return llm.Response{}, fmt.Errorf("decode Gemini candidate: %w", err)
	}
	for key, value := range partMetadata {
		metadata = PutMetadata(metadata, key, value)
	}
	if raw := candidateMetadata["groundingMetadata"]; len(raw) != 0 {
		grounded, consumed, err := applyGeminiGrounding(content, raw)
		if err != nil {
			return llm.Response{}, err
		}
		content = grounded
		if consumed {
			delete(candidateMetadata, "groundingMetadata")
		}
	}
	if len(candidateMetadata) != 0 {
		raw, err := json.Marshal(candidateMetadata)
		if err != nil {
			return llm.Response{}, err
		}
		metadata = PutMetadata(metadata, "gemini.candidate", raw)
	}
	response := llm.Response{
		ID:         wire.ResponseID,
		Model:      wire.ModelVersion,
		Content:    content,
		StopReason: decodeGeminiFinishReason(candidate.FinishReason, content),
		Metadata:   metadata,
	}
	if wire.UsageMetadata != nil {
		response.Usage = usageFromMetadata(wire.UsageMetadata)
	}
	return response, nil
}

func EncodeGenerateContentResponse(response llm.Response) ([]byte, error) {
	parts, err := encodeGeminiParts(response.Content, make(map[string]string))
	if err != nil {
		return nil, fmt.Errorf("encode Gemini response content: %w", err)
	}
	finishReason, err := encodeGeminiFinishReason(response.StopReason)
	if err != nil {
		return nil, err
	}
	wire := generateContentResponse{
		Candidates: []geminiCandidate{{
			Content:      geminiContent{Role: "model", Parts: parts},
			FinishReason: finishReason,
		}},
		UsageMetadata: usageMetadata(response.Usage),
		ModelVersion:  response.Model,
		ResponseID:    response.ID,
	}
	data, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode Gemini generateContent response: %w", err)
	}
	return data, nil
}

var geminiFinishReasons = map[string]llm.StopReason{
	"":                   llm.StopReasonEndTurn,
	"STOP":               llm.StopReasonEndTurn,
	"MAX_TOKENS":         llm.StopReasonMaxTokens,
	"SAFETY":             llm.StopReasonContentBlock,
	"RECITATION":         llm.StopReasonContentBlock,
	"BLOCKLIST":          llm.StopReasonContentBlock,
	"PROHIBITED_CONTENT": llm.StopReasonContentBlock,
	"SPII":               llm.StopReasonContentBlock,
}

var geminiFinishReasonValues = map[llm.StopReason]string{
	llm.StopReasonEndTurn:      "STOP",
	llm.StopReasonStopSequence: "STOP",
	llm.StopReasonToolUse:      "STOP",
	llm.StopReasonMaxTokens:    "MAX_TOKENS",
	llm.StopReasonContentBlock: "SAFETY",
}

func decodeGeminiFinishReason(reason string, content []llm.ContentBlock) llm.StopReason {
	for _, block := range content {
		if _, ok := block.(llm.ToolCallBlock); ok {
			return llm.StopReasonToolUse
		}
	}
	return DecodeStopReason(reason, geminiFinishReasons)
}

func encodeGeminiFinishReason(reason llm.StopReason) (string, error) {
	return EncodeStopReason(reason, "for Gemini", geminiFinishReasonValues)
}

func usageFromMetadata(metadata *geminiUsageMetadata) llm.Usage {
	return llm.Usage{
		InputTokens:     metadata.PromptTokenCount,
		OutputTokens:    metadata.CandidatesTokenCount,
		CacheReadTokens: metadata.CachedContentTokenCount,
		ReasoningTokens: metadata.ThoughtsTokenCount,
	}
}

func usageMetadata(usage llm.Usage) *geminiUsageMetadata {
	return &geminiUsageMetadata{
		PromptTokenCount:        usage.InputTokens,
		CandidatesTokenCount:    usage.OutputTokens,
		CachedContentTokenCount: usage.CacheReadTokens,
		ThoughtsTokenCount:      usage.ReasoningTokens,
		TotalTokenCount:         usage.InputTokens + usage.OutputTokens,
	}
}

func applyGeminiGrounding(content []llm.ContentBlock, raw json.RawMessage) ([]llm.ContentBlock, bool, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, false, fmt.Errorf("decode Gemini groundingMetadata: %w", err)
	}
	for key := range object {
		if key != "groundingChunks" && key != "groundingSupports" && key != "webSearchQueries" {
			return content, false, nil
		}
	}

	var grounding struct {
		WebSearchQueries []string `json:"webSearchQueries"`
		Chunks           []struct {
			Web *struct {
				URI   string `json:"uri"`
				Title string `json:"title"`
			} `json:"web,omitempty"`
		} `json:"groundingChunks"`
		Supports []struct {
			GroundingChunkIndices []int `json:"groundingChunkIndices"`
			Segment               struct {
				PartIndex  int `json:"partIndex"`
				StartIndex int `json:"startIndex"`
				EndIndex   int `json:"endIndex"`
			} `json:"segment"`
		} `json:"groundingSupports"`
	}
	if err := json.Unmarshal(raw, &grounding); err != nil {
		return nil, false, fmt.Errorf("decode Gemini grounding metadata: %w", err)
	}

	out := append([]llm.ContentBlock(nil), content...)
	runeTables := make(map[int][]int, len(out))
	for _, support := range grounding.Supports {
		if support.Segment.PartIndex < 0 || support.Segment.PartIndex >= len(out) {
			return nil, false, fmt.Errorf("Gemini grounding segment partIndex %d is out of range", support.Segment.PartIndex)
		}
		text, ok := out[support.Segment.PartIndex].(llm.TextBlock)
		if !ok {
			return nil, false, fmt.Errorf("Gemini grounding segment references non-text part %d", support.Segment.PartIndex)
		}
		table, ok := runeTables[support.Segment.PartIndex]
		if !ok {
			table = buildRunePrefixTable(text.Text)
			runeTables[support.Segment.PartIndex] = table
		}
		start, err := runeIndexFromPrefixTable(text.Text, table, support.Segment.StartIndex)
		if err != nil {
			return nil, false, err
		}
		end, err := runeIndexFromPrefixTable(text.Text, table, support.Segment.EndIndex)
		if err != nil {
			return nil, false, err
		}
		for _, index := range support.GroundingChunkIndices {
			if index < 0 || index >= len(grounding.Chunks) || grounding.Chunks[index].Web == nil || grounding.Chunks[index].Web.URI == "" {
				return content, false, nil
			}
			web := grounding.Chunks[index].Web
			text.Citations = append(text.Citations, llm.URLCitation{
				StartIndex: start,
				EndIndex:   end,
				URL:        web.URI,
				Title:      web.Title,
			})
		}
		out[support.Segment.PartIndex] = text
	}
	if len(grounding.WebSearchQueries) != 0 {
		out = append([]llm.ContentBlock{llm.WebSearchCallBlock{
			Queries: append([]string(nil), grounding.WebSearchQueries...),
		}}, out...)
	}
	return out, true, nil
}

func runeIndexForByteOffset(text string, offset int) (int, error) {
	return runeIndexFromPrefixTable(text, buildRunePrefixTable(text), offset)
}

// buildRunePrefixTable returns prefix[i], the rune count of text[:i], for
// every byte index i. One table per text part makes repeated grounding offset
// lookups O(1) instead of re-scanning the prefix on every segment.
func buildRunePrefixTable(text string) []int {
	prefix := make([]int, len(text)+1)
	count := 0
	for i := 0; i < len(text); {
		prefix[i] = count
		_, width := utf8.DecodeRuneInString(text[i:])
		if width < 1 {
			width = 1
		}
		count++
		for j := 1; j < width && i+j <= len(text); j++ {
			prefix[i+j] = count - 1
		}
		i += width
	}
	prefix[len(text)] = count
	return prefix
}

func runeIndexFromPrefixTable(text string, prefix []int, offset int) (int, error) {
	if offset < 0 || offset > len(text) {
		return 0, fmt.Errorf("Gemini grounding byte offset %d is out of range", offset)
	}
	if len(prefix) != len(text)+1 {
		return runeIndexForByteOffsetSlow(text, offset)
	}
	if offset != len(text) && offset > 0 && (text[offset]&0xc0) == 0x80 {
		return 0, fmt.Errorf("Gemini grounding byte offset %d splits a UTF-8 code point", offset)
	}
	return prefix[offset], nil
}

func runeIndexForByteOffsetSlow(text string, offset int) (int, error) {
	if offset < 0 || offset > len(text) {
		return 0, fmt.Errorf("Gemini grounding byte offset %d is out of range", offset)
	}
	if offset != len(text) && offset > 0 && (text[offset]&0xc0) == 0x80 {
		return 0, fmt.Errorf("Gemini grounding byte offset %d splits a UTF-8 code point", offset)
	}
	return len([]rune(text[:offset])), nil
}

func decodeGeminiResponseFormat(raw json.RawMessage) (*llm.ResponseFormat, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return nil, fmt.Errorf("decode Gemini responseFormat: %w", err)
	}
	textRaw, ok := object["text"]
	if !ok || len(object) != 1 {
		return nil, fmt.Errorf("Gemini responseFormat translation supports text output only")
	}
	var text struct {
		MIMEType string          `json:"mimeType"`
		Schema   json.RawMessage `json:"schema"`
	}
	if err := json.Unmarshal(textRaw, &text); err != nil {
		return nil, fmt.Errorf("decode Gemini responseFormat.text: %w", err)
	}
	if text.MIMEType != "APPLICATION_JSON" && text.MIMEType != "application/json" {
		return nil, fmt.Errorf("unsupported Gemini responseFormat text mimeType %q", text.MIMEType)
	}
	if len(text.Schema) == 0 || !json.Valid(text.Schema) {
		return nil, fmt.Errorf("Gemini JSON responseFormat requires a valid schema")
	}
	return &llm.ResponseFormat{JSONSchema: append(json.RawMessage(nil), text.Schema...), Strict: true}, nil
}

func encodeGeminiResponseFormat(format *llm.ResponseFormat) (json.RawMessage, error) {
	if format == nil {
		return nil, nil
	}
	if len(format.JSONSchema) == 0 || !json.Valid(format.JSONSchema) {
		return nil, fmt.Errorf("Gemini structured output requires a valid JSON schema")
	}
	return json.Marshal(map[string]any{
		"text": map[string]any{
			"mimeType": "APPLICATION_JSON",
			"schema":   json.RawMessage(format.JSONSchema),
		},
	})
}

func StreamGenerateContentPath(model string) (string, error) {
	model = strings.TrimSpace(strings.TrimPrefix(model, "models/"))
	if model == "" {
		return "", fmt.Errorf("Gemini model must not be empty")
	}
	return "/v1beta/models/" + url.PathEscape(model) + ":streamGenerateContent", nil
}

type geminiDecodeBlock struct {
	index     int
	kind      string
	toolID    string
	toolName  string
	arguments string
}

type geminiStreamDecoder struct {
	emit       func(llm.StreamEvent) error
	started    bool
	stopped    bool
	sawTool    bool
	nextBlock  int
	active     *geminiDecodeBlock
	responseID string
	model      string
}

func DecodeGenerateContentStream(r io.Reader, emit func(llm.StreamEvent) error) error {
	decoder := &geminiStreamDecoder{emit: emit}
	if err := Decode(r, decoder.decodeEvent); err != nil {
		return err
	}
	if decoder.started && !decoder.stopped {
		return fmt.Errorf("Gemini stream ended without finishReason")
	}
	return nil
}

func (d *geminiStreamDecoder) decodeEvent(event llm.Event) error {
	if len(event.Data) == 0 || string(event.Data) == "[DONE]" {
		return nil
	}
	var chunk generateContentResponse
	if err := json.Unmarshal(event.Data, &chunk); err != nil {
		return fmt.Errorf("decode Gemini stream chunk: %w", err)
	}
	if !d.started {
		d.started = true
		d.responseID = chunk.ResponseID
		d.model = chunk.ModelVersion
		if err := d.emit(llm.StreamEvent{
			Type:       llm.StreamEventResponseStart,
			ResponseID: d.responseID,
			Model:      d.model,
		}); err != nil {
			return err
		}
	}
	if chunk.UsageMetadata != nil {
		usage := usageFromMetadata(chunk.UsageMetadata)
		if err := d.emit(llm.StreamEvent{Type: llm.StreamEventUsage, Usage: &usage}); err != nil {
			return err
		}
	}
	if len(chunk.Candidates) > 1 {
		return fmt.Errorf("Gemini stream chunk has %d candidates; translation requires exactly one", len(chunk.Candidates))
	}
	if len(chunk.Candidates) == 0 {
		return nil
	}
	candidate := chunk.Candidates[0]
	for _, part := range candidate.Content.Parts {
		if err := d.decodePart(part); err != nil {
			return err
		}
	}
	if candidate.FinishReason == "" {
		return nil
	}
	stop := decodeGeminiFinishReason(candidate.FinishReason, nil)
	if d.sawTool && stop == llm.StopReasonEndTurn {
		stop = llm.StopReasonToolUse
	}
	if stop == llm.StopReasonUnknown {
		return fmt.Errorf("unsupported Gemini finishReason %q", candidate.FinishReason)
	}
	if err := d.closeActive(); err != nil {
		return err
	}
	d.stopped = true
	return d.emit(llm.StreamEvent{Type: llm.StreamEventResponseStop, StopReason: stop})
}

func (d *geminiStreamDecoder) decodePart(part geminiPart) error {
	if part.Thought {
		if part.Text == nil || *part.Text == "" {
			return nil
		}
		if err := d.ensureReasoning(); err != nil {
			return err
		}
		return d.emit(llm.StreamEvent{Type: llm.StreamEventReasoningDelta, Index: d.active.index, ReasoningDelta: *part.Text})
	}
	if part.ThoughtSignature != "" && (part.Text == nil || *part.Text == "") && part.FunctionCall == nil && part.InlineData == nil && part.FileData == nil && part.FunctionResponse == nil {
		return nil
	}
	if part.Text != nil {
		if err := d.ensureText(); err != nil {
			return err
		}
		if *part.Text == "" {
			return nil
		}
		return d.emit(llm.StreamEvent{
			Type:      llm.StreamEventTextDelta,
			Index:     d.active.index,
			TextDelta: *part.Text,
		})
	}
	if part.FunctionCall != nil {
		return d.decodeFunctionCall(*part.FunctionCall)
	}
	if part.InlineData != nil || part.FileData != nil || part.FunctionResponse != nil {
		return fmt.Errorf("Gemini streamed output part cannot be represented by the current canonical stream")
	}
	return fmt.Errorf("Gemini stream contained an empty or unsupported part")
}

func (d *geminiStreamDecoder) ensureText() error {
	if d.active != nil && d.active.kind == "text" {
		return nil
	}
	if err := d.closeActive(); err != nil {
		return err
	}
	block := &geminiDecodeBlock{index: d.nextBlock, kind: "text"}
	d.nextBlock++
	d.active = block
	return d.emit(llm.StreamEvent{
		Type:  llm.StreamEventContentStart,
		Index: block.index,
		Block: llm.TextBlock{},
	})
}

func (d *geminiStreamDecoder) ensureReasoning() error {
	if d.active != nil && d.active.kind == "reasoning" {
		return nil
	}
	if err := d.closeActive(); err != nil {
		return err
	}
	block := &geminiDecodeBlock{index: d.nextBlock, kind: "reasoning"}
	d.nextBlock++
	d.active = block
	return d.emit(llm.StreamEvent{Type: llm.StreamEventContentStart, Index: block.index, Block: llm.ReasoningBlock{}})
}

func (d *geminiStreamDecoder) decodeFunctionCall(call geminiFunctionCall) error {
	id := call.ID
	if id == "" && d.active != nil && d.active.kind == "tool" && d.active.toolName == call.Name {
		id = d.active.toolID
	}
	if id == "" {
		id = fmt.Sprintf("gemini_call_%d", d.nextBlock)
	}
	if d.active == nil || d.active.kind != "tool" || d.active.toolID != id || d.active.toolName != call.Name {
		if err := d.closeActive(); err != nil {
			return err
		}
		block := &geminiDecodeBlock{index: d.nextBlock, kind: "tool", toolID: id, toolName: call.Name}
		d.nextBlock++
		d.active = block
		d.sawTool = true
		if err := d.emit(llm.StreamEvent{
			Type:  llm.StreamEventToolCallStart,
			Index: block.index,
			Block: llm.ToolCallBlock{ID: id, Name: call.Name, Arguments: json.RawMessage(`{}`)},
		}); err != nil {
			return err
		}
	}
	args := call.Args
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if !isJSONObject(args) {
		return fmt.Errorf("Gemini function call %q args must be a JSON object", call.Name)
	}
	encoded, err := compactJSON(args)
	if err != nil {
		return err
	}
	previous := d.active.arguments
	if encoded == previous {
		return nil
	}
	if previous != "" && !strings.HasPrefix(encoded, previous) {
		return fmt.Errorf("Gemini function call %q changed non-incrementally across stream chunks", call.Name)
	}
	delta := strings.TrimPrefix(encoded, previous)
	d.active.arguments = encoded
	if delta == "" {
		return nil
	}
	return d.emit(llm.StreamEvent{
		Type:  llm.StreamEventToolCallDelta,
		Index: d.active.index,
		ToolCallDelta: &llm.ToolCallDelta{
			ID:             id,
			Name:           call.Name,
			ArgumentsDelta: delta,
		},
	})
}

func (d *geminiStreamDecoder) closeActive() error {
	if d.active == nil {
		return nil
	}
	index := d.active.index
	d.active = nil
	return d.emit(llm.StreamEvent{Type: llm.StreamEventContentStop, Index: index})
}

type geminiEncodeBlock struct {
	index     int
	toolID    string
	toolName  string
	arguments strings.Builder
}

type GenerateContentStreamEncoder struct {
	w           io.Writer
	responseID  string
	model       string
	started     bool
	stopped     bool
	latestUsage llm.Usage
	tools       map[int]*geminiEncodeBlock
}

func NewGenerateContentStreamEncoder(w io.Writer) *GenerateContentStreamEncoder {
	return &GenerateContentStreamEncoder{w: w, tools: make(map[int]*geminiEncodeBlock)}
}

func (e *GenerateContentStreamEncoder) Encode(event llm.StreamEvent) error {
	switch event.Type {
	case llm.StreamEventResponseStart:
		if e.started {
			return fmt.Errorf("Gemini stream received duplicate response start")
		}
		e.started = true
		e.responseID = event.ResponseID
		e.model = event.Model
		return nil
	case llm.StreamEventContentStart:
		return nil
	case llm.StreamEventTextDelta:
		return e.writeChunk([]geminiPart{{Text: stringPointer(event.TextDelta)}}, "", nil)
	case llm.StreamEventToolCallStart:
		block, ok := event.Block.(llm.ToolCallBlock)
		if !ok {
			return fmt.Errorf("tool_call_start block is %T", event.Block)
		}
		e.tools[event.Index] = &geminiEncodeBlock{index: event.Index, toolID: block.ID, toolName: block.Name}
		return nil
	case llm.StreamEventToolCallDelta:
		state, ok := e.tools[event.Index]
		if !ok {
			return fmt.Errorf("tool_call_delta for unopened block %d", event.Index)
		}
		if event.ToolCallDelta == nil {
			return fmt.Errorf("tool_call_delta is missing delta payload")
		}
		state.arguments.WriteString(event.ToolCallDelta.ArgumentsDelta)
		return nil
	case llm.StreamEventContentStop:
		state, ok := e.tools[event.Index]
		if !ok {
			return nil
		}
		delete(e.tools, event.Index)
		arguments := state.arguments.String()
		if arguments == "" {
			arguments = "{}"
		}
		raw := json.RawMessage(arguments)
		if !isJSONObject(raw) {
			return fmt.Errorf("tool call %q streamed arguments are not a JSON object", state.toolName)
		}
		return e.writeChunk([]geminiPart{{FunctionCall: &geminiFunctionCall{
			ID: state.toolID, Name: state.toolName, Args: raw,
		}}}, "", nil)
	case llm.StreamEventUsage:
		if event.Usage != nil {
			e.latestUsage = *event.Usage
		}
		return nil
	case llm.StreamEventResponseStop:
		if len(e.tools) != 0 {
			indexes := make([]int, 0, len(e.tools))
			for index := range e.tools {
				indexes = append(indexes, index)
			}
			sort.Ints(indexes)
			return fmt.Errorf("Gemini stream stopped with open tool block %d", indexes[0])
		}
		finish, err := encodeGeminiFinishReason(event.StopReason)
		if err != nil {
			return err
		}
		e.stopped = true
		usage := usageMetadata(e.latestUsage)
		return e.writeChunk(nil, finish, usage)
	case llm.StreamEventReasoningDelta:
		return fmt.Errorf("reasoning stream events are not supported by Gemini generateContent translation")
	case llm.StreamEventError:
		return fmt.Errorf("upstream stream errors cannot be represented as Gemini generateContent chunks")
	default:
		return fmt.Errorf("unsupported canonical stream event %q", event.Type)
	}
}

func (e *GenerateContentStreamEncoder) writeChunk(parts []geminiPart, finish string, usage *geminiUsageMetadata) error {
	chunk := generateContentResponse{
		Candidates: []geminiCandidate{{
			Content:      geminiContent{Role: "model", Parts: parts},
			FinishReason: finish,
		}},
		UsageMetadata: usage,
		ModelVersion:  e.model,
		ResponseID:    e.responseID,
	}
	return WriteJSON(e.w, "", chunk)
}

func stringPointer(value string) *string { return &value }

func GenerateContentPath(model string) (string, error) {
	model = strings.TrimSpace(strings.TrimPrefix(model, "models/"))
	if model == "" {
		return "", fmt.Errorf("Gemini model must not be empty")
	}
	return "/v1beta/models/" + url.PathEscape(model) + ":generateContent", nil
}

func DecodeGenerateContentRequest(data []byte) (llm.Request, error) {
	var wire generateContentRequest
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Request{}, fmt.Errorf("decode Gemini generateContent request: %w", err)
	}

	var topObject map[string]json.RawMessage
	if err := json.Unmarshal(data, &topObject); err != nil {
		return llm.Request{}, err
	}
	metadata, err := MetadataFromObject(topObject,
		[]string{"contents", "tools", "toolConfig", "systemInstruction", "generationConfig"},
		map[string][]string{
			"generationConfig": {"maxOutputTokens", "temperature", "topP", "stopSequences", "thinkingConfig", "responseFormat"},
			"toolConfig":       {"functionCallingConfig"},
		})
	if err != nil {
		return llm.Request{}, err
	}

	request := llm.Request{Metadata: metadata}
	if wire.GenerationConfig != nil {
		request.MaxOutputTokens = wire.GenerationConfig.MaxOutputTokens
		request.Temperature = wire.GenerationConfig.Temperature
		request.TopP = wire.GenerationConfig.TopP
		request.Stop = append([]string(nil), wire.GenerationConfig.StopSequences...)
		if wire.GenerationConfig.ThinkingConfig != nil {
			reasoning, err := decodeGeminiThinking(*wire.GenerationConfig.ThinkingConfig)
			if err != nil {
				return llm.Request{}, err
			}
			request.Reasoning = reasoning
		}
		if len(wire.GenerationConfig.ResponseFormat) != 0 {
			format, err := decodeGeminiResponseFormat(wire.GenerationConfig.ResponseFormat)
			if err != nil {
				return llm.Request{}, err
			}
			request.ResponseFormat = format
		}
	}
	if wire.SystemInstruction != nil {
		content, messageMetadata, err := decodeGeminiParts(wire.SystemInstruction.Parts, 0, nil)
		if err != nil {
			return llm.Request{}, fmt.Errorf("decode Gemini systemInstruction: %w", err)
		}
		request.Messages = append(request.Messages, llm.Message{Role: llm.RoleSystem, Content: content, Metadata: messageMetadata})
	}

	callNames := make(map[string]string)
	for i, content := range wire.Contents {
		role, err := decodeGeminiRole(content.Role)
		if err != nil {
			return llm.Request{}, fmt.Errorf("content %d: %w", i, err)
		}
		blocks, messageMetadata, err := decodeGeminiParts(content.Parts, i+1, callNames)
		if err != nil {
			return llm.Request{}, fmt.Errorf("content %d: %w", i, err)
		}
		request.Messages = append(request.Messages, llm.Message{Role: role, Content: blocks, Metadata: messageMetadata})
	}

	for _, tool := range wire.Tools {
		if len(tool.GoogleSearch) != 0 {
			request.Tools = append(request.Tools, llm.Tool{Kind: llm.ToolKindWebSearch})
		}
		for _, function := range tool.FunctionDeclarations {
			schema := function.Parameters
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object"}`)
			}
			request.Tools = append(request.Tools, llm.Tool{
				Kind:        llm.ToolKindFunction,
				Name:        function.Name,
				Description: function.Description,
				InputSchema: append(json.RawMessage(nil), schema...),
			})
		}
	}
	if wire.ToolConfig != nil && wire.ToolConfig.FunctionCallingConfig != nil {
		choice, err := decodeGeminiToolChoice(*wire.ToolConfig.FunctionCallingConfig)
		if err != nil {
			return llm.Request{}, err
		}
		request.ToolChoice = choice
	}
	if err := request.Validate(); err != nil {
		return llm.Request{}, fmt.Errorf("validate Gemini request: %w", err)
	}
	return request, nil
}

func EncodeGenerateContentRequest(request llm.Request) ([]byte, error) {
	if err := request.Validate(); err != nil {
		return nil, fmt.Errorf("validate canonical request: %w", err)
	}

	wire := generateContentRequest{}
	callNames := make(map[string]string)
	for _, message := range request.Messages {
		parts, err := encodeGeminiParts(message.Content, callNames)
		if err != nil {
			return nil, err
		}
		switch message.Role {
		case llm.RoleSystem:
			if wire.SystemInstruction == nil {
				wire.SystemInstruction = &geminiContent{}
			}
			wire.SystemInstruction.Parts = append(wire.SystemInstruction.Parts, parts...)
		case llm.RoleUser:
			wire.Contents = append(wire.Contents, geminiContent{Role: "user", Parts: parts})
		case llm.RoleAssistant:
			wire.Contents = append(wire.Contents, geminiContent{Role: "model", Parts: parts})
		default:
			return nil, fmt.Errorf("canonical role %q cannot be encoded as Gemini content", message.Role)
		}
	}
	if len(request.Tools) != 0 {
		functions := make([]geminiFunctionDeclaration, 0, len(request.Tools))
		for _, tool := range request.Tools {
			switch tool.Kind {
			case "", llm.ToolKindFunction:
				functions = append(functions, geminiFunctionDeclaration{
					Name:        tool.Name,
					Description: tool.Description,
					Parameters:  append(json.RawMessage(nil), tool.InputSchema...),
				})
			case llm.ToolKindWebSearch:
				wire.Tools = append(wire.Tools, geminiTool{GoogleSearch: json.RawMessage(`{}`)})
			default:
				return nil, fmt.Errorf("canonical tool kind %q cannot be encoded as Gemini tool", tool.Kind)
			}
		}
		if len(functions) != 0 {
			wire.Tools = append(wire.Tools, geminiTool{FunctionDeclarations: functions})
		}
	}
	if request.ToolChoice != nil {
		config, err := encodeGeminiToolChoice(*request.ToolChoice)
		if err != nil {
			return nil, err
		}
		wire.ToolConfig = &geminiToolConfig{FunctionCallingConfig: &config}
	}
	if request.MaxOutputTokens != nil || request.Temperature != nil || request.TopP != nil || len(request.Stop) != 0 || request.Reasoning != nil || request.ResponseFormat != nil {
		wire.GenerationConfig = &geminiGenerationConfig{
			MaxOutputTokens: request.MaxOutputTokens,
			Temperature:     request.Temperature,
			TopP:            request.TopP,
			StopSequences:   append([]string(nil), request.Stop...),
		}
		if request.Reasoning != nil {
			thinking, err := encodeGeminiThinking(*request.Reasoning)
			if err != nil {
				return nil, err
			}
			wire.GenerationConfig.ThinkingConfig = thinking
		}
		if request.ResponseFormat != nil {
			format, err := encodeGeminiResponseFormat(request.ResponseFormat)
			if err != nil {
				return nil, err
			}
			wire.GenerationConfig.ResponseFormat = format
		}
	}
	data, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode Gemini generateContent request: %w", err)
	}
	return data, nil
}

func decodeGeminiThinking(config geminiThinkingConfig) (*llm.ReasoningConfig, error) {
	reasoning := &llm.ReasoningConfig{Enabled: true}
	if config.IncludeThoughts != nil {
		if *config.IncludeThoughts {
			reasoning.Summary = "auto"
		} else {
			reasoning.Summary = "none"
		}
	}
	if config.ThinkingBudget != nil {
		reasoning.BudgetTokens = *config.ThinkingBudget
		switch *config.ThinkingBudget {
		case 0:
			reasoning.Enabled = false
		case -1:
			reasoning.Mode = "dynamic"
		}
	}
	if config.ThinkingLevel != "" {
		reasoning.Effort = strings.ToLower(config.ThinkingLevel)
	}
	return reasoning, nil
}

func encodeGeminiThinking(reasoning llm.ReasoningConfig) (*geminiThinkingConfig, error) {
	config := &geminiThinkingConfig{}
	switch reasoning.Summary {
	case "":
	case "none":
		value := false
		config.IncludeThoughts = &value
	case "auto", "concise", "detailed":
		value := true
		config.IncludeThoughts = &value
	default:
		return nil, fmt.Errorf("unsupported canonical reasoning summary %q for Gemini", reasoning.Summary)
	}

	switch {
	case reasoning.BudgetTokens != 0:
		if reasoning.BudgetTokens < -1 {
			return nil, fmt.Errorf("invalid Gemini thinking budget %d", reasoning.BudgetTokens)
		}
		budget := reasoning.BudgetTokens
		config.ThinkingBudget = &budget
	case reasoning.Mode == "dynamic":
		budget := -1
		config.ThinkingBudget = &budget
	case reasoning.Effort != "":
		switch reasoning.Effort {
		case "none":
			budget := 0
			config.ThinkingBudget = &budget
		case "minimal", "low", "medium", "high":
			config.ThinkingLevel = strings.ToUpper(reasoning.Effort)
		default:
			return nil, fmt.Errorf("unsupported Gemini thinking effort %q", reasoning.Effort)
		}
	case reasoning.Mode == "disabled":
		budget := 0
		config.ThinkingBudget = &budget
	}
	return config, nil
}

var geminiRoles = map[string]llm.Role{
	"":      llm.RoleUser,
	"user":  llm.RoleUser,
	"model": llm.RoleAssistant,
}

func decodeGeminiRole(role string) (llm.Role, error) {
	return DecodeRole(role, "Gemini", geminiRoles)
}

func decodeGeminiToolChoice(config geminiFunctionCallingConfig) (*llm.ToolChoice, error) {
	switch strings.ToUpper(config.Mode) {
	case "", "AUTO":
		return &llm.ToolChoice{Mode: llm.ToolChoiceAuto}, nil
	case "NONE":
		return &llm.ToolChoice{Mode: llm.ToolChoiceNone}, nil
	case "ANY":
		if len(config.AllowedFunctionNames) == 1 {
			return &llm.ToolChoice{Mode: llm.ToolChoiceNamed, Name: config.AllowedFunctionNames[0]}, nil
		}
		if len(config.AllowedFunctionNames) == 0 {
			return &llm.ToolChoice{Mode: llm.ToolChoiceRequired}, nil
		}
		return nil, fmt.Errorf("Gemini allowedFunctionNames with multiple names has no canonical tool-choice equivalent")
	default:
		return nil, fmt.Errorf("unsupported Gemini function calling mode %q", config.Mode)
	}
}

func encodeGeminiToolChoice(choice llm.ToolChoice) (geminiFunctionCallingConfig, error) {
	switch choice.Mode {
	case llm.ToolChoiceAuto:
		return geminiFunctionCallingConfig{Mode: "AUTO"}, nil
	case llm.ToolChoiceRequired:
		return geminiFunctionCallingConfig{Mode: "ANY"}, nil
	case llm.ToolChoiceNone:
		return geminiFunctionCallingConfig{Mode: "NONE"}, nil
	case llm.ToolChoiceNamed:
		return geminiFunctionCallingConfig{Mode: "ANY", AllowedFunctionNames: []string{choice.Name}}, nil
	default:
		return geminiFunctionCallingConfig{}, fmt.Errorf("unsupported canonical tool choice %q for Gemini", choice.Mode)
	}
}

const geminiLivePath = "/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"

type GeminiBridge struct {
	bearerTokens BearerTokenResolver
}

func NewGeminiBridge(bearerTokens BearerTokenResolver) *GeminiBridge {
	return &GeminiBridge{bearerTokens: bearerTokens}
}

// ServeOpenAIRealtimeToGemini establishes the Gemini Live upstream before
// upgrading the downstream connection. Failures returned from this method are
// therefore safe for route fallback. After the downstream upgrade succeeds,
// the bridge owns the session and reports failures as Realtime error events.
func (b *GeminiBridge) ServeOpenAIRealtimeToGemini(w http.ResponseWriter, r *http.Request, target provider.Target, requestedModel, targetModel string) error {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return fmt.Errorf("realtime bridge target %q is not Gemini", target.ID)
	}
	upstreamURL, header, err := b.upstreamHandshake(r.Context(), target)
	if err != nil {
		return err
	}
	upstream, _, err := Dial(r.Context(), upstreamURL, header)
	if err != nil {
		return fmt.Errorf("dial Gemini Live upstream: %w", err)
	}

	downstream, err := Accept(w, r)
	if err != nil {
		_ = upstream.Close()
		return fmt.Errorf("upgrade OpenAI Realtime downstream: %w", err)
	}
	defer downstream.Close()
	defer upstream.Close()

	if err := sendSessionCreated(downstream, r.Context(), requestedModel); err != nil {
		// The downstream socket is already upgraded, so report the failure as
		// a Realtime error event instead of leaving the session silent.
		if payload, encodeErr := EncodeRealtimeError("session_error", err.Error()); encodeErr == nil {
			_ = downstream.WriteText(r.Context(), payload)
		}
	}

	bridge := NewRealtimeSessionBridge(targetModel)
	b.runSession(r.Context(), downstream, upstream, bridge)
	return nil
}

func sendSessionCreated(downstream *Conn, ctx context.Context, model string) error {
	created, err := EncodeRealtimeSessionCreated(model)
	if err != nil {
		return err
	}
	return downstream.WriteText(ctx, created)
}

func (b *GeminiBridge) upstreamHandshake(ctx context.Context, target provider.Target) (string, http.Header, error) {
	u, err := url.Parse(target.BaseURL)
	if err != nil {
		return "", nil, fmt.Errorf("parse Gemini base URL: %w", err)
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "wss", "ws":
	default:
		return "", nil, fmt.Errorf("unsupported Gemini base URL scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return "", nil, errors.New("Gemini base URL is missing host")
	}
	u.Path = geminiLivePath
	u.RawPath = ""
	query := u.Query()
	query.Del("key")
	u.RawQuery = query.Encode()

	header := make(http.Header)
	if b.bearerTokens != nil {
		token, found, resolveErr := b.bearerTokens.BearerToken(ctx, target.ID)
		if resolveErr != nil {
			return "", nil, fmt.Errorf("resolve Gemini Live OAuth token: %w", resolveErr)
		}
		if found && strings.TrimSpace(token) != "" {
			header.Set("Authorization", "Bearer "+token)
			return u.String(), header, nil
		}
	}
	if strings.TrimSpace(target.APIKey) == "" {
		return "", nil, errors.New("Gemini Live target has no usable credential")
	}
	header.Set("X-Goog-Api-Key", target.APIKey)
	return u.String(), header, nil
}

func (b *GeminiBridge) runSession(ctx context.Context, downstream, upstream *Conn, bridge *RealtimeSessionBridge) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	setupReady := make(chan struct{})
	var setupReadyOnce sync.Once
	errCh := make(chan error, 2)

	go func() {
		errCh <- b.clientToGemini(ctx, downstream, upstream, bridge, setupReady)
	}()
	go func() {
		errCh <- b.geminiToClient(ctx, upstream, downstream, bridge, setupReady, &setupReadyOnce)
	}()

	err := <-errCh
	if err != nil && !errors.Is(err, ErrClosed) && !errors.Is(err, context.Canceled) {
		payload, encodeErr := EncodeRealtimeError("translation_error", err.Error())
		if encodeErr == nil {
			errorCtx, errorCancel := context.WithTimeout(context.Background(), time.Second)
			_ = downstream.WriteText(errorCtx, payload)
			errorCancel()
		}
	}
	cancel()
	_ = downstream.Close()
	_ = upstream.Close()
}

func (b *GeminiBridge) clientToGemini(ctx context.Context, downstream, upstream *Conn, bridge *RealtimeSessionBridge, setupReady <-chan struct{}) error {
	for {
		message, err := downstream.ReadText(ctx)
		if err != nil {
			return err
		}
		for {
			payloads, translateErr := bridge.ClientMessage(message)
			if errors.Is(translateErr, ErrRealtimeSetupPending) {
				select {
				case <-setupReady:
					continue
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if translateErr != nil {
				return translateErr
			}
			for _, payload := range payloads {
				if err := upstream.WriteText(ctx, payload); err != nil {
					return err
				}
			}
			break
		}
	}
}

func (b *GeminiBridge) geminiToClient(ctx context.Context, upstream, downstream *Conn, bridge *RealtimeSessionBridge, setupReady chan struct{}, setupReadyOnce *sync.Once) error {
	for {
		message, err := upstream.ReadText(ctx)
		if err != nil {
			return err
		}
		payloads, err := bridge.ServerMessage(message)
		if err != nil {
			return err
		}
		if bridge.SetupComplete() {
			setupReadyOnce.Do(func() { close(setupReady) })
		}
		for _, payload := range payloads {
			if err := downstream.WriteText(ctx, payload); err != nil {
				return err
			}
		}
	}
}
