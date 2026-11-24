package handler

// runtime.handler.go — Translation runtime orchestration, fallback, background/conversation/state.
import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/domain/responsestate"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// ---- from runtime.go ----
type Runtime struct {
	client        provider.UpstreamClient
	responseState responsestate.Store
	logger        *slog.Logger
	backgroundMu  sync.Mutex
	background    map[string]backgroundJob
}

func New(logger *slog.Logger, client provider.UpstreamClient) *Runtime {
	return NewWithResponseStateStore(logger, client, newMemoryResponseStateStore())
}

func NewWithResponseStateStore(logger *slog.Logger, client provider.UpstreamClient, responseState responsestate.Store) *Runtime {
	if responseState == nil {
		responseState = newMemoryResponseStateStore()
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Runtime{
		client:        client,
		responseState: responseState,
		logger:        logger,
		background:    make(map[string]backgroundJob),
	}
}

func (r *Runtime) OpenAIChatToAnthropic(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolAnthropic {
		return provider.UpstreamCallResponse{}, fmt.Errorf("translation target %q is not Anthropic", target.ID)
	}

	request, err := DecodeChatRequest(body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = OpenAIToAnthropicRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, err
	}
	encoded, err := EncodeMessagesRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}

	response, err := r.client.Do(ctx, target, provider.UpstreamCallRequest{
		Method: http.MethodPost,
		Path:   "/v1/messages",
		Header: httpHeaderToMap(header),
		Body:   encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}

	canonical, err := DecodeMessagesResponse(response.Body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	canonical, err = AnthropicToOpenAIResponse(canonical)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	encodedResponse, err := EncodeChatResponse(canonical)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	response.Body = encodedResponse
	response.Header = httpHeaderToMap(translatedHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

func (r *Runtime) AnthropicMessagesToOpenAI(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return provider.UpstreamCallResponse{}, fmt.Errorf("translation target %q is not OpenAI-compatible", target.ID)
	}

	request, err := DecodeMessagesRequest(body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = AnthropicToOpenAIRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, err
	}
	encoded, err := EncodeChatRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}

	response, err := r.client.Do(ctx, target, provider.UpstreamCallRequest{
		Method: http.MethodPost,
		Path:   "/v1/chat/completions",
		Header: httpHeaderToMap(header),
		Body:   encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}

	canonical, err := DecodeChatResponse(response.Body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	canonical, err = OpenAIToAnthropicResponse(canonical)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	encodedResponse, err := EncodeMessagesResponse(canonical)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	response.Body = encodedResponse
	response.Header = httpHeaderToMap(translatedHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

func translatedHeaders(source http.Header) http.Header {
	header := make(http.Header)
	for _, key := range []string{
		"Retry-After",
		"X-Request-ID",
		"RateLimit-Limit",
		"RateLimit-Remaining",
		"RateLimit-Reset",
		"X-RateLimit-Limit",
		"X-RateLimit-Remaining",
		"X-RateLimit-Reset",
	} {
		if value := source.Get(key); value != "" {
			header.Set(key, value)
		}
	}
	header.Set("Content-Type", "application/json")
	return header
}

// ---- from runtime_anthropic_gemini.go ----
func (r *Runtime) AnthropicMessagesToGemini(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return provider.UpstreamCallResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}
	request, err := DecodeMessagesRequest(body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = AnthropicToGeminiRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, err
	}
	encoded, err := EncodeGenerateContentRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	path, err := GenerateContentPath(model)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	response, err := r.client.Do(ctx, target, provider.UpstreamCallRequest{Method: http.MethodPost, Path: path, Header: httpHeaderToMap(header), Body: encoded})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}
	canonical, err := DecodeGenerateContentResponse(response.Body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	canonical, err = GeminiToAnthropicResponse(canonical)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	encodedResponse, err := EncodeMessagesResponse(canonical)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	response.Body = encodedResponse
	response.Header = httpHeaderToMap(translatedHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

func (r *Runtime) GeminiGenerateContentToAnthropic(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolAnthropic {
		return provider.UpstreamCallResponse{}, fmt.Errorf("translation target %q is not Anthropic", target.ID)
	}
	request, err := DecodeGenerateContentRequest(body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = GeminiToAnthropicRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, err
	}
	encoded, err := EncodeMessagesRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	response, err := r.client.Do(ctx, target, provider.UpstreamCallRequest{Method: http.MethodPost, Path: "/v1/messages", Header: httpHeaderToMap(header), Body: encoded})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}
	canonical, err := DecodeMessagesResponse(response.Body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	canonical, err = AnthropicToGeminiResponse(canonical)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	encodedResponse, err := EncodeGenerateContentResponse(canonical)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	response.Body = encodedResponse
	response.Header = httpHeaderToMap(translatedHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

// ---- from runtime_anthropic_gemini_stream.go ----
func (r *Runtime) AnthropicMessagesToGeminiStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return provider.UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}
	request, err := DecodeMessagesRequest(body)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = AnthropicToGeminiStreamRequest(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, err
	}
	encoded, err := EncodeGenerateContentRequest(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	path, err := StreamGenerateContentPath(model)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	response, err := r.client.Stream(ctx, target, provider.UpstreamCallRequest{
		Method:   http.MethodPost,
		Path:     path,
		RawQuery: "alt=sse",
		Header:   httpHeaderToMap(streamRequestHeaders(header)),
		Body:     encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}
	translated := translateStream(response.Body, func(source io.Reader, sink io.Writer) error {
		encoder := NewMessagesStreamEncoder(sink)
		return DecodeGenerateContentStream(source, func(event llm.StreamEvent) error {
			if err := GeminiToAnthropicStreamEvent(event); err != nil {
				return err
			}
			return encoder.Encode(event)
		})
	})
	primed, err := primeStream(translated)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapResponse(err)
	}
	response.Body = primed
	response.Header = httpHeaderToMap(translatedStreamHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

func (r *Runtime) GeminiStreamGenerateContentToAnthropic(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolAnthropic {
		return provider.UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Anthropic", target.ID)
	}
	request, err := DecodeGenerateContentRequest(body)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = GeminiToAnthropicStreamRequest(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, err
	}
	encoded, err := EncodeMessagesRequest(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	response, err := r.client.Stream(ctx, target, provider.UpstreamCallRequest{
		Method: http.MethodPost,
		Path:   "/v1/messages",
		Header: httpHeaderToMap(streamRequestHeaders(header)),
		Body:   encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}
	translated := translateStream(response.Body, func(source io.Reader, sink io.Writer) error {
		encoder := NewGenerateContentStreamEncoder(sink)
		return DecodeMessagesStream(source, func(event llm.StreamEvent) error {
			if err := AnthropicToGeminiStreamEvent(event); err != nil {
				return err
			}
			return encoder.Encode(event)
		})
	})
	primed, err := primeStream(translated)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapResponse(err)
	}
	response.Body = primed
	response.Header = httpHeaderToMap(translatedStreamHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

// ---- from runtime_background.go ----
type backgroundJob struct {
	cancel context.CancelFunc
	state  BackgroundResponseState
}

type backgroundResponsesWork func(context.Context) (provider.UpstreamCallResponse, llm.Response, error)

func (r *Runtime) startBackgroundResponses(model string, plan responseStatePlan, work backgroundResponsesWork) (provider.UpstreamCallResponse, error) {
	if plan.state == nil || !plan.state.Background {
		return provider.UpstreamCallResponse{}, fmt.Errorf("background response requires background state")
	}
	if !plan.state.Store {
		return provider.UpstreamCallResponse{}, fmt.Errorf("background response requires store=true")
	}

	id, err := newGatewayResponseID()
	if err != nil {
		return provider.UpstreamCallResponse{}, err
	}
	state := BackgroundResponseState{
		ID:                 id,
		Model:              model,
		Status:             "queued",
		PreviousResponseID: plan.state.PreviousResponseID,
		ConversationID:     plan.state.ConversationID,
		Store:              true,
		CreatedAt:          time.Now().Unix(),
	}
	payload, err := EncodeBackgroundResponseState(state)
	if err != nil {
		return provider.UpstreamCallResponse{}, err
	}
	if err := r.responseState.SaveResponse(context.Background(), id, responsestate.Record{
		Messages:    cloneStateMessages(plan.history),
		Continuable: false,
		Payload:     payload,
		Status:      state.Status,
		ExpiresAt:   time.Now().Add(responsestate.BackgroundRetention),
	}); err != nil {
		return provider.UpstreamCallResponse{}, err
	}

	bgctx, cancel := context.WithTimeout(context.Background(), responsestate.BackgroundRetention)
	r.backgroundMu.Lock()
	if r.background == nil {
		r.background = make(map[string]backgroundJob)
	}
	r.background[id] = backgroundJob{cancel: cancel, state: state}
	r.backgroundMu.Unlock()

	go r.runBackgroundResponses(bgctx, id, plan, work)

	return provider.UpstreamCallResponse{
		StatusCode: http.StatusOK,
		Header:     map[string][]string{"Content-Type": {"application/json"}},
		Body:       payload,
	}, nil
}

func (r *Runtime) runBackgroundResponses(ctx context.Context, id string, plan responseStatePlan, work backgroundResponsesWork) {
	defer func() {
		r.backgroundMu.Lock()
		if job, ok := r.background[id]; ok {
			job.cancel()
			delete(r.background, id)
		}
		r.backgroundMu.Unlock()
	}()

	r.setBackgroundStatus(id, "in_progress", "")

	upstreamResponse, response, err := work(ctx)
	if ctx.Err() != nil {
		r.setBackgroundStatus(id, "failed", ctx.Err().Error())
		return
	}
	if err != nil {
		r.setBackgroundStatus(id, "failed", err.Error())
		return
	}
	if upstreamResponse.StatusCode < 200 || upstreamResponse.StatusCode >= 300 {
		r.setBackgroundStatus(id, "failed", ErrorMessage(upstreamResponse.Body, upstreamResponse.StatusCode))
		return
	}

	job, ok := r.claimBackgroundJob(id)
	if !ok {
		return
	}
	job.cancel()
	response.ID = id
	response.PreviousResponseID = plan.state.PreviousResponseID
	response.ConversationID = plan.state.ConversationID
	response.Background = true
	response.Store = true
	if err := r.persistResponsesState(context.Background(), plan, response); err != nil {
		payload, encodeErr := EncodeBackgroundResponseState(BackgroundResponseState{
			ID:                 id,
			Model:              job.state.Model,
			Status:             "failed",
			PreviousResponseID: job.state.PreviousResponseID,
			ConversationID:     job.state.ConversationID,
			Store:              true,
			CreatedAt:          job.state.CreatedAt,
			ErrorMessage:       err.Error(),
		})
		if encodeErr == nil {
			record, loadErr := r.responseState.LoadResponse(context.Background(), id)
			if loadErr == nil {
				record.Payload = payload
				record.Status = "failed"
				record.Continuable = false
				if err := r.responseState.SaveResponse(context.Background(), id, record); err != nil {
					r.logger.Warn("persist failed background response", "response", id, "error", err)
				}
			}
		}
	}
}

func (r *Runtime) claimBackgroundJob(id string) (backgroundJob, bool) {
	r.backgroundMu.Lock()
	defer r.backgroundMu.Unlock()
	job, ok := r.background[id]
	if ok {
		delete(r.background, id)
	}
	return job, ok
}

func (r *Runtime) cancelBackgroundResponse(ctx context.Context, id string) (bool, error) {
	job, ok := r.claimBackgroundJob(id)
	if !ok {
		return false, nil
	}
	job.cancel()
	job.state.Status = "cancelled"
	payload, err := EncodeBackgroundResponseState(job.state)
	if err != nil {
		return true, err
	}
	record, err := r.responseState.LoadResponse(ctx, id)
	if err != nil {
		return true, err
	}
	record.Payload = payload
	record.Status = "cancelled"
	record.Continuable = false
	if record.ExpiresAt.IsZero() {
		record.ExpiresAt = time.Now().Add(responsestate.BackgroundRetention)
	}
	return true, r.responseState.SaveResponse(ctx, id, record)
}

func (r *Runtime) setBackgroundStatus(id, status, message string) {
	r.backgroundMu.Lock()
	job, ok := r.background[id]
	if ok {
		job.state.Status = status
		job.state.ErrorMessage = message
		r.background[id] = job
	}
	r.backgroundMu.Unlock()
	if !ok {
		return
	}
	payload, err := EncodeBackgroundResponseState(job.state)
	if err != nil {
		return
	}
	ctx := context.Background()
	record, err := r.responseState.LoadResponse(ctx, id)
	if err != nil {
		return
	}
	record.Payload = payload
	record.Status = status
	record.Continuable = false
	if err := r.responseState.SaveResponse(ctx, id, record); err != nil {
		r.logger.Warn("persist background response status", "response", id, "status", status, "error", err)
	}
}

func newGatewayResponseID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate response id: %w", err)
	}
	return "resp_gateway_" + hex.EncodeToString(raw[:]), nil
}

// ---- from runtime_conversation.go ----
type conversationRequest struct {
	Metadata map[string]string `json:"metadata"`
	Items    json.RawMessage   `json:"items"`
}

type conversationObject struct {
	ID        string            `json:"id"`
	Object    string            `json:"object"`
	CreatedAt int64             `json:"created_at"`
	Metadata  map[string]string `json:"metadata"`
}

func (r *Runtime) HandleConversation(ctx context.Context, method, path string, body []byte) (int, []byte, bool, error) {
	trimmed := strings.TrimPrefix(path, "/v1/conversations")
	if trimmed == path {
		return 0, nil, false, nil
	}
	if trimmed == "" || trimmed == "/" {
		if method != http.MethodPost {
			return 0, nil, false, nil
		}
		return r.createConversation(ctx, body)
	}
	id := strings.Trim(strings.TrimPrefix(trimmed, "/"), "/")
	if id == "" || strings.Contains(id, "/") {
		return 0, nil, false, nil
	}
	switch method {
	case http.MethodGet:
		return r.retrieveConversation(ctx, id)
	case http.MethodPost:
		return r.updateConversation(ctx, id, body)
	case http.MethodDelete:
		return r.deleteConversation(ctx, id)
	default:
		return 0, nil, false, nil
	}
}

func (r *Runtime) createConversation(ctx context.Context, body []byte) (int, []byte, bool, error) {
	var request conversationRequest
	if len(body) != 0 {
		if err := json.Unmarshal(body, &request); err != nil {
			return 0, nil, true, fmt.Errorf("decode conversation create request: %w", err)
		}
	}
	if err := validateConversationMetadata(request.Metadata); err != nil {
		return 0, nil, true, err
	}
	var messages []llm.Message
	if len(request.Items) != 0 && string(request.Items) != "null" {
		decoded, err := DecodeConversationItems(request.Items)
		if err != nil {
			return 0, nil, true, fmt.Errorf("decode conversation items: %w", err)
		}
		if len(decoded) > 20 {
			return 0, nil, true, fmt.Errorf("conversation create supports at most 20 initial items")
		}
		messages = decoded
	}
	id, err := newConversationID()
	if err != nil {
		return 0, nil, true, err
	}
	conversation := responsestate.Conversation{
		ID:          id,
		CreatedAt:   time.Now(),
		Metadata:    cloneConversationMetadata(request.Metadata),
		Messages:    messages,
		Continuable: true,
	}
	if err := r.responseState.SaveConversation(ctx, conversation); err != nil {
		return 0, nil, true, err
	}
	encoded, err := json.Marshal(conversationJSON(conversation))
	return http.StatusOK, encoded, true, err
}

func (r *Runtime) retrieveConversation(ctx context.Context, id string) (int, []byte, bool, error) {
	conversation, err := r.responseState.LoadConversation(ctx, id)
	if errors.Is(err, responsestate.ErrNotFound) {
		return conversationNotFound(id)
	}
	if err != nil {
		return 0, nil, true, err
	}
	encoded, err := json.Marshal(conversationJSON(conversation))
	return http.StatusOK, encoded, true, err
}

func (r *Runtime) updateConversation(ctx context.Context, id string, body []byte) (int, []byte, bool, error) {
	conversation, err := r.responseState.LoadConversation(ctx, id)
	if errors.Is(err, responsestate.ErrNotFound) {
		return conversationNotFound(id)
	}
	if err != nil {
		return 0, nil, true, err
	}
	var request struct {
		Metadata map[string]string `json:"metadata"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return 0, nil, true, fmt.Errorf("decode conversation update request: %w", err)
	}
	if err := validateConversationMetadata(request.Metadata); err != nil {
		return 0, nil, true, err
	}
	conversation.Metadata = cloneConversationMetadata(request.Metadata)
	if err := r.responseState.SaveConversation(ctx, conversation); err != nil {
		return 0, nil, true, err
	}
	encoded, err := json.Marshal(conversationJSON(conversation))
	return http.StatusOK, encoded, true, err
}

func (r *Runtime) deleteConversation(ctx context.Context, id string) (int, []byte, bool, error) {
	if err := r.responseState.DeleteConversation(ctx, id); errors.Is(err, responsestate.ErrNotFound) {
		return conversationNotFound(id)
	} else if err != nil {
		return 0, nil, true, err
	}
	encoded, err := json.Marshal(map[string]any{
		"id":      id,
		"object":  "conversation.deleted",
		"deleted": true,
	})
	return http.StatusOK, encoded, true, err
}

func conversationJSON(conversation responsestate.Conversation) conversationObject {
	return conversationObject{
		ID:        conversation.ID,
		Object:    "conversation",
		CreatedAt: conversation.CreatedAt.Unix(),
		Metadata:  cloneConversationMetadata(conversation.Metadata),
	}
}

func conversationNotFound(id string) (int, []byte, bool, error) {
	encoded, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": fmt.Sprintf("conversation %q was not found", id),
			"type":    "invalid_request_error",
			"code":    "conversation_not_found",
		},
	})
	return http.StatusNotFound, encoded, true, err
}

func validateConversationMetadata(metadata map[string]string) error {
	if len(metadata) > 16 {
		return fmt.Errorf("conversation metadata supports at most 16 entries")
	}
	for key, value := range metadata {
		if len(key) > 64 {
			return fmt.Errorf("conversation metadata key exceeds 64 characters")
		}
		if len(value) > 512 {
			return fmt.Errorf("conversation metadata value for %q exceeds 512 characters", key)
		}
	}
	return nil
}

func newConversationID() (string, error) {
	var raw [18]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate conversation id: %w", err)
	}
	return "conv_" + base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

// ---- from runtime_events.go ----
const (
	maxBufferedResponsesEvents = 8192
	maxBufferedResponsesBytes  = 8 << 20
)

type responsesEventBuffer struct {
	events []llm.StreamEvent
	bytes  int
}

func (b *responsesEventBuffer) Append(event llm.StreamEvent) error {
	if len(b.events) >= maxBufferedResponsesEvents {
		return fmt.Errorf("buffered Responses stream exceeds %d events", maxBufferedResponsesEvents)
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("measure buffered Responses stream event: %w", err)
	}
	if len(encoded) > maxBufferedResponsesBytes-b.bytes {
		return fmt.Errorf("buffered Responses stream exceeds %d bytes", maxBufferedResponsesBytes)
	}
	b.events = append(b.events, event)
	b.bytes += len(encoded)
	return nil
}

func (b *responsesEventBuffer) Events() []llm.StreamEvent {
	return b.events
}

// ---- from runtime_gemini.go ----
func (r *Runtime) OpenAIChatToGemini(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return provider.UpstreamCallResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}

	request, err := DecodeChatRequest(body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = OpenAIToGeminiRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, err
	}
	encoded, err := EncodeGenerateContentRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	path, err := GenerateContentPath(model)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}

	response, err := r.client.Do(ctx, target, provider.UpstreamCallRequest{
		Method: http.MethodPost,
		Path:   path,
		Header: httpHeaderToMap(header),
		Body:   encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}

	canonical, err := DecodeGenerateContentResponse(response.Body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	canonical, err = GeminiToOpenAIResponse(canonical)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	encodedResponse, err := EncodeChatResponse(canonical)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	response.Body = encodedResponse
	response.Header = httpHeaderToMap(translatedHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

func (r *Runtime) GeminiGenerateContentToOpenAI(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return provider.UpstreamCallResponse{}, fmt.Errorf("translation target %q is not OpenAI-compatible", target.ID)
	}

	request, err := DecodeGenerateContentRequest(body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = GeminiToOpenAIRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, err
	}
	encoded, err := EncodeChatRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}

	response, err := r.client.Do(ctx, target, provider.UpstreamCallRequest{
		Method: http.MethodPost,
		Path:   "/v1/chat/completions",
		Header: httpHeaderToMap(header),
		Body:   encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}

	canonical, err := DecodeChatResponse(response.Body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	canonical, err = OpenAIToGeminiResponse(canonical)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	encodedResponse, err := EncodeGenerateContentResponse(canonical)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	response.Body = encodedResponse
	response.Header = httpHeaderToMap(translatedHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

// ---- from runtime_gemini_responses.go ----
func (r *Runtime) OpenAIResponsesToGemini(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return provider.UpstreamCallResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}

	request, err := DecodeResponsesRequest(body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, statePlan, err := r.resolveResponsesState(ctx, request)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	request, err = ResponsesToGeminiRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, err
	}
	encoded, err := EncodeGenerateContentRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	path, err := GenerateContentPath(model)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}

	work := func(workCtx context.Context) (provider.UpstreamCallResponse, llm.Response, error) {
		response, err := r.client.Do(workCtx, target, provider.UpstreamCallRequest{
			Method: http.MethodPost,
			Path:   path,
			Header: httpHeaderToMap(header),
			Body:   encoded,
		})
		if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
			return response, llm.Response{}, err
		}

		canonical, err := DecodeGenerateContentResponse(response.Body)
		if err != nil {
			return provider.UpstreamCallResponse{}, llm.Response{}, llm.WrapResponse(err)
		}
		canonical, err = GeminiToResponsesResponse(canonical)
		if err != nil {
			return provider.UpstreamCallResponse{}, llm.Response{}, llm.WrapResponse(err)
		}
		return response, canonical, nil
	}
	if statePlan.state != nil && statePlan.state.Background {
		return r.startBackgroundResponses(model, statePlan, work)
	}
	response, canonical, err := work(ctx)
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}
	if statePlan.state != nil {
		canonical.PreviousResponseID = statePlan.state.PreviousResponseID
		canonical.ConversationID = statePlan.state.ConversationID
		canonical.Background = statePlan.state.Background
		canonical.Store = statePlan.state.Store
	}
	if err := r.persistResponsesState(ctx, statePlan, canonical); err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	encodedResponse, err := EncodeResponsesResponse(canonical)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	response.Body = encodedResponse
	response.Header = httpHeaderToMap(translatedHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

// ---- from runtime_gemini_stream.go ----
func (r *Runtime) OpenAIChatToGeminiStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return provider.UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}
	request, err := DecodeChatRequest(body)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, options, err := OpenAIToGeminiStreamRequest(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, err
	}
	encoded, err := EncodeGenerateContentRequest(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	path, err := StreamGenerateContentPath(model)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	response, err := r.client.Stream(ctx, target, provider.UpstreamCallRequest{
		Method:   http.MethodPost,
		Path:     path,
		RawQuery: "alt=sse",
		Header:   httpHeaderToMap(streamRequestHeaders(header)),
		Body:     encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}
	translated := translateStream(response.Body, func(source io.Reader, sink io.Writer) error {
		encoder := NewChatStreamEncoder(sink, options.IncludeUsage)
		return DecodeGenerateContentStream(source, func(event llm.StreamEvent) error {
			if err := GeminiToOpenAIStreamEvent(event); err != nil {
				return err
			}
			return encoder.Encode(event)
		})
	})
	primed, err := primeStream(translated)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapResponse(err)
	}
	response.Body = primed
	response.Header = httpHeaderToMap(translatedStreamHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

func (r *Runtime) OpenAIResponsesToGeminiStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return provider.UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}
	request, err := DecodeResponsesRequest(body)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, statePlan, err := r.resolveResponsesState(ctx, request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	request, options, err := ResponsesToGeminiStreamRequest(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, err
	}
	encoded, err := EncodeGenerateContentRequest(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	path, err := StreamGenerateContentPath(model)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	response, err := r.client.Stream(ctx, target, provider.UpstreamCallRequest{
		Method:   http.MethodPost,
		Path:     path,
		RawQuery: "alt=sse",
		Header:   httpHeaderToMap(streamRequestHeaders(header)),
		Body:     encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}
	translated := translateStream(response.Body, func(source io.Reader, sink io.Writer) error {
		encoder := NewResponsesStreamEncoder(sink, options.IncludeObfuscation)
		if statePlan.state != nil {
			encoder.SetState(statePlan.state.PreviousResponseID, statePlan.state.ConversationID, statePlan.state.Store)
		}
		stateAccumulator := newResponseStateStreamAccumulator()
		if !options.BufferRefusals {
			return DecodeGenerateContentStream(source, func(event llm.StreamEvent) error {
				if err := GeminiToResponsesStreamEvent(event); err != nil {
					return err
				}
				if err := stateAccumulator.Observe(event); err != nil {
					return err
				}
				if event.Type == llm.StreamEventResponseStop {
					if err := stateAccumulator.Persist(ctx, r, statePlan); err != nil {
						return err
					}
				}
				return encoder.Encode(event)
			})
		}
		var buffer responsesEventBuffer
		if err := DecodeGenerateContentStream(source, func(event llm.StreamEvent) error {
			if err := GeminiToResponsesBufferedStreamEvent(event); err != nil {
				return err
			}
			if err := stateAccumulator.Observe(event); err != nil {
				return err
			}
			return buffer.Append(event)
		}); err != nil {
			return err
		}
		events := buffer.Events()
		if err := stateAccumulator.Persist(ctx, r, statePlan); err != nil {
			return err
		}
		if bufferedResponsesRefusal(events) {
			encoder.SetRefusalMode(true)
		}
		for _, event := range events {
			if err := encoder.Encode(event); err != nil {
				return err
			}
		}
		return nil
	})
	primed, err := primeStream(translated)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapResponse(err)
	}
	response.Body = primed
	response.Header = httpHeaderToMap(translatedStreamHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

func (r *Runtime) GeminiStreamGenerateContentToOpenAI(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return provider.UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not OpenAI-compatible", target.ID)
	}
	request, err := DecodeGenerateContentRequest(body)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = GeminiToOPENAISTREAMREQUEST(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, err
	}
	encoded, err := EncodeChatRequest(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	response, err := r.client.Stream(ctx, target, provider.UpstreamCallRequest{
		Method: http.MethodPost,
		Path:   "/v1/chat/completions",
		Header: httpHeaderToMap(streamRequestHeaders(header)),
		Body:   encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}
	translated := translateStream(response.Body, func(source io.Reader, sink io.Writer) error {
		encoder := NewGenerateContentStreamEncoder(sink)
		return DecodeChatStream(source, func(event llm.StreamEvent) error {
			if err := OpenAIToGeminiStreamEvent(event); err != nil {
				return err
			}
			return encoder.Encode(event)
		})
	})
	primed, err := primeStream(translated)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapResponse(err)
	}
	response.Body = primed
	response.Header = httpHeaderToMap(translatedStreamHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

func bufferedResponsesRefusal(events []llm.StreamEvent) bool {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == llm.StreamEventResponseStop {
			return events[i].StopReason == llm.StopReasonContentBlock
		}
	}
	return false
}

// ---- from runtime_realtime.go ----
var (
	ErrRealtimeSetupRequired = errors.New("realtime bridge requires session setup before content")
	ErrRealtimeSetupPending  = errors.New("realtime bridge is waiting for Gemini Live setupComplete")
)

// RealtimeSessionBridge owns the protocol state for one OpenAI Realtime ->
// Gemini Live text/function session. Network transports feed complete WebSocket
// text messages into ClientMessage and ServerMessage.
type RealtimeSessionBridge struct {
	mu            sync.Mutex
	clientEncoder *LiveClientEncoder
	streamDecoder *LiveStreamDecoder
	serverEncoder *RealtimeServerEncoder
	setupSent     bool
	setupComplete bool
	toolCalls     map[string]string
}

func NewRealtimeSessionBridge(geminiModel string) *RealtimeSessionBridge {
	return &RealtimeSessionBridge{
		clientEncoder: NewLiveClientEncoder(geminiModel),
		streamDecoder: NewLiveStreamDecoder(geminiModel),
		serverEncoder: NewRealtimeServerEncoder(),
		toolCalls:     make(map[string]string),
	}
}

// ClientMessage translates one OpenAI Realtime client event into Gemini Live
// client messages. The first portable event must configure the session. Gemini
// content is held at the boundary until setupComplete has been observed.
func (b *RealtimeSessionBridge) ClientMessage(data []byte) ([][]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	event, err := DecodeRealtimeEvent(data)
	if err != nil {
		return nil, llm.WrapRequest(err)
	}
	if event.ToolResult != nil && event.ToolResult.Name == "" {
		name, ok := b.toolCalls[event.ToolResult.ToolCallID]
		if !ok {
			return nil, llm.WrapRequest(fmt.Errorf("unknown realtime tool call %q", event.ToolResult.ToolCallID))
		}
		event.ToolResult.Name = name
	}
	if err := OpenAIRealtimeToGeminiTextEvent(event); err != nil {
		return nil, err
	}

	isSetup := event.Type == "session_start" || event.Type == "session_update"
	if !b.setupSent && !isSetup {
		return nil, ErrRealtimeSetupRequired
	}
	if b.setupSent && !b.setupComplete && !isSetup {
		return nil, ErrRealtimeSetupPending
	}

	payload, err := b.clientEncoder.Encode(event)
	if err != nil {
		return nil, llm.WrapRequest(err)
	}
	if isSetup {
		b.setupSent = true
	}
	if event.ToolResult != nil {
		delete(b.toolCalls, event.ToolResult.ToolCallID)
	}
	return [][]byte{payload}, nil
}

// ServerMessage translates one Gemini Live server message into OpenAI
// Realtime server events. setupComplete is consumed as bridge state; provider-
// local lifecycle controls fail explicitly until an exact OpenAI mapping exists.
func (b *RealtimeSessionBridge) ServerMessage(data []byte) ([][]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	message, err := DecodeLiveServerMessage(data)
	if err != nil {
		return nil, llm.WrapResponse(err)
	}
	if message.SetupComplete {
		if !b.setupSent {
			return nil, llm.WrapResponse(errors.New("Gemini Live sent setupComplete before setup"))
		}
		b.setupComplete = true
	}
	if len(message.GoAway) != 0 {
		return nil, llm.WrapResponse(errors.New("Gemini Live goAway has no portable OpenAI Realtime mapping"))
	}
	if len(message.SessionResumptionUpdate) != 0 {
		return nil, llm.WrapResponse(errors.New("Gemini Live session resumption state has no portable OpenAI Realtime mapping"))
	}
	if len(message.ToolCall) != 0 {
		if err := b.rememberToolCalls(message.ToolCall); err != nil {
			return nil, llm.WrapResponse(err)
		}
	}

	events, err := b.streamDecoder.Decode(message)
	if err != nil {
		return nil, llm.WrapResponse(err)
	}
	var payloads [][]byte
	for _, event := range events {
		encoded, encodeErr := b.serverEncoder.Encode(event)
		if encodeErr != nil {
			return nil, llm.WrapResponse(fmt.Errorf("encode OpenAI Realtime server event: %w", encodeErr))
		}
		payloads = append(payloads, encoded...)
	}
	return payloads, nil
}

func (b *RealtimeSessionBridge) rememberToolCalls(data json.RawMessage) error {
	var wire struct {
		FunctionCalls []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"functionCalls"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return fmt.Errorf("decode Gemini Live tool-call correlation: %w", err)
	}
	for _, call := range wire.FunctionCalls {
		if call.ID == "" || call.Name == "" {
			return errors.New("Gemini Live function call is missing id or name")
		}
		b.toolCalls[call.ID] = call.Name
	}
	return nil
}

func (b *RealtimeSessionBridge) SetupComplete() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.setupComplete
}

// ---- from runtime_response.go ----
func (r *Runtime) HandleStoredResponse(ctx context.Context, method, path string) (int, []byte, bool, error) {
	trimmed := strings.TrimPrefix(path, "/v1/responses/")
	if trimmed == path || trimmed == "" {
		return 0, nil, false, nil
	}
	if trimmed == "compact" {
		return 0, nil, false, nil
	}
	if strings.HasSuffix(trimmed, "/cancel") {
		id := strings.TrimSuffix(trimmed, "/cancel")
		if id == "" || strings.Contains(id, "/") || method != http.MethodPost {
			return 0, nil, false, nil
		}
		cancelled, err := r.cancelBackgroundResponse(ctx, id)
		if err != nil {
			return 0, nil, true, err
		}
		if !cancelled {
			if _, loadErr := r.responseState.LoadResponse(ctx, id); loadErr == nil {
				payload, marshalErr := json.Marshal(map[string]any{
					"error": map[string]any{
						"message": "response " + id + " is not cancellable",
						"type":    "invalid_request_error",
						"code":    "response_not_cancellable",
					},
				})
				return http.StatusBadRequest, payload, true, marshalErr
			} else if !errors.Is(loadErr, responsestate.ErrNotFound) {
				return 0, nil, true, loadErr
			}
			return 0, nil, false, nil
		}
		record, err := r.responseState.LoadResponse(ctx, id)
		if err != nil {
			return 0, nil, true, err
		}
		return http.StatusOK, append([]byte(nil), record.Payload...), true, nil
	}
	if strings.Contains(trimmed, "/") {
		return 0, nil, false, nil
	}
	switch method {
	case http.MethodGet:
		record, err := r.responseState.LoadResponse(ctx, trimmed)
		if errors.Is(err, responsestate.ErrNotFound) {
			return 0, nil, false, nil
		}
		if err != nil {
			return 0, nil, true, err
		}
		if len(record.Payload) == 0 {
			return responseNotFound(trimmed)
		}
		return http.StatusOK, append([]byte(nil), record.Payload...), true, nil
	case http.MethodDelete:
		if cancelled, err := r.cancelBackgroundResponse(ctx, trimmed); err != nil {
			return 0, nil, true, err
		} else if cancelled {
			// Cancellation removes the job before deletion so the worker cannot
			// recreate a terminal response after the resource has been deleted.
		}
		if err := r.responseState.DeleteResponse(ctx, trimmed); errors.Is(err, responsestate.ErrNotFound) {
			return 0, nil, false, nil
		} else if err != nil {
			return 0, nil, true, err
		}
		payload, err := json.Marshal(map[string]any{
			"id":      trimmed,
			"object":  "response.deleted",
			"deleted": true,
		})
		return http.StatusOK, payload, true, err
	default:
		return 0, nil, false, nil
	}
}

func responseNotFound(id string) (int, []byte, bool, error) {
	payload, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": "response " + id + " was not found",
			"type":    "invalid_request_error",
			"code":    "response_not_found",
		},
	})
	return http.StatusNotFound, payload, true, err
}

// ---- from runtime_responses.go ----
func (r *Runtime) OpenAIResponsesToAnthropic(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolAnthropic {
		return provider.UpstreamCallResponse{}, fmt.Errorf("translation target %q is not Anthropic", target.ID)
	}

	request, err := DecodeResponsesRequest(body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, statePlan, err := r.resolveResponsesState(ctx, request)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	request, err = ResponsesToAnthropicRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, err
	}
	encoded, err := EncodeMessagesRequest(request)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}

	work := func(workCtx context.Context) (provider.UpstreamCallResponse, llm.Response, error) {
		response, err := r.client.Do(workCtx, target, provider.UpstreamCallRequest{
			Method: http.MethodPost,
			Path:   "/v1/messages",
			Header: httpHeaderToMap(header),
			Body:   encoded,
		})
		if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
			return response, llm.Response{}, err
		}

		canonical, err := DecodeMessagesResponse(response.Body)
		if err != nil {
			return provider.UpstreamCallResponse{}, llm.Response{}, llm.WrapResponse(err)
		}
		canonical, err = AnthropicToResponsesResponse(canonical)
		if err != nil {
			return provider.UpstreamCallResponse{}, llm.Response{}, llm.WrapResponse(err)
		}
		return response, canonical, nil
	}
	if statePlan.state != nil && statePlan.state.Background {
		return r.startBackgroundResponses(model, statePlan, work)
	}
	response, canonical, err := work(ctx)
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}
	if statePlan.state != nil {
		canonical.PreviousResponseID = statePlan.state.PreviousResponseID
		canonical.ConversationID = statePlan.state.ConversationID
		canonical.Background = statePlan.state.Background
		canonical.Store = statePlan.state.Store
	}
	if err := r.persistResponsesState(ctx, statePlan, canonical); err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	encodedResponse, err := EncodeResponsesResponse(canonical)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapResponse(err)
	}
	response.Body = encodedResponse
	response.Header = httpHeaderToMap(translatedHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

// ---- from runtime_responses_stream.go ----
func (r *Runtime) OpenAIResponsesToAnthropicStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolAnthropic {
		return provider.UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Anthropic", target.ID)
	}

	request, err := DecodeResponsesRequest(body)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, statePlan, err := r.resolveResponsesState(ctx, request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	request, options, err := ResponsesToAnthropicStreamRequest(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, err
	}
	encoded, err := EncodeMessagesRequest(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}

	response, err := r.client.Stream(ctx, target, provider.UpstreamCallRequest{
		Method: http.MethodPost,
		Path:   "/v1/messages",
		Header: httpHeaderToMap(streamRequestHeaders(header)),
		Body:   encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}

	translated := translateStream(response.Body, func(source io.Reader, sink io.Writer) error {
		encoder := NewResponsesStreamEncoder(sink, options.IncludeObfuscation)
		if statePlan.state != nil {
			encoder.SetState(statePlan.state.PreviousResponseID, statePlan.state.ConversationID, statePlan.state.Store)
		}
		stateAccumulator := newResponseStateStreamAccumulator()
		if !options.BufferRefusals {
			return DecodeMessagesStream(source, func(event llm.StreamEvent) error {
				if err := AnthropicToResponsesStreamEvent(event); err != nil {
					return err
				}
				if err := stateAccumulator.Observe(event); err != nil {
					return err
				}
				if event.Type == llm.StreamEventResponseStop {
					if err := stateAccumulator.Persist(ctx, r, statePlan); err != nil {
						return err
					}
				}
				return encoder.Encode(event)
			})
		}
		var buffer responsesEventBuffer
		if err := DecodeMessagesStream(source, func(event llm.StreamEvent) error {
			if err := AnthropicToResponsesBufferedStreamEvent(event); err != nil {
				return err
			}
			if err := stateAccumulator.Observe(event); err != nil {
				return err
			}
			return buffer.Append(event)
		}); err != nil {
			return err
		}
		events := buffer.Events()
		if err := stateAccumulator.Persist(ctx, r, statePlan); err != nil {
			return err
		}
		if bufferedResponsesRefusal(events) {
			encoder.SetRefusalMode(true)
		}
		for _, event := range events {
			if err := encoder.Encode(event); err != nil {
				return err
			}
		}
		return nil
	})
	primed, err := primeStream(translated)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapResponse(err)
	}
	response.Body = primed
	response.Header = httpHeaderToMap(translatedStreamHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

// ---- from runtime_state.go ----
type memoryResponseStateStore struct {
	mu            sync.RWMutex
	responses     map[string]responsestate.Record
	conversations map[string]responsestate.Conversation
}

func newMemoryResponseStateStore() *memoryResponseStateStore {
	return &memoryResponseStateStore{
		responses:     make(map[string]responsestate.Record),
		conversations: make(map[string]responsestate.Conversation),
	}
}

func (s *memoryResponseStateStore) LoadResponse(_ context.Context, id string) (responsestate.Record, error) {
	s.mu.RLock()
	record, ok := s.responses[id]
	expired := ok && !record.ExpiresAt.IsZero() && time.Now().After(record.ExpiresAt)
	s.mu.RUnlock()
	if !ok {
		return responsestate.Record{}, responsestate.ErrNotFound
	}
	if expired {
		s.mu.Lock()
		delete(s.responses, id)
		s.mu.Unlock()
		return responsestate.Record{}, responsestate.ErrNotFound
	}
	record.Messages = cloneStateMessages(record.Messages)
	record.Payload = append([]byte(nil), record.Payload...)
	return record, nil
}

func (s *memoryResponseStateStore) SaveResponse(_ context.Context, id string, record responsestate.Record) error {
	if id == "" {
		return fmt.Errorf("response state id must not be empty")
	}
	record.Messages = cloneStateMessages(record.Messages)
	record.Payload = append([]byte(nil), record.Payload...)
	if record.ExpiresAt.IsZero() {
		record.ExpiresAt = time.Now().Add(responsestate.DefaultRetention)
	}
	s.mu.Lock()
	s.responses[id] = record
	s.mu.Unlock()
	return nil
}

func (s *memoryResponseStateStore) DeleteResponse(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.responses[id]; !ok {
		return responsestate.ErrNotFound
	}
	delete(s.responses, id)
	return nil
}

type responseStatePlan struct {
	state        *llm.ResponseState
	history      []llm.Message
	conversation *responsestate.Conversation
}

func (r *Runtime) resolveResponsesState(ctx context.Context, request llm.Request) (llm.Request, responseStatePlan, error) {
	state := request.ResponseState
	if state == nil {
		return request, responseStatePlan{}, nil
	}
	instructionCount := state.InstructionMessages
	if instructionCount < 0 || instructionCount > len(request.Messages) {
		return llm.Request{}, responseStatePlan{}, fmt.Errorf("invalid Responses instruction boundary")
	}
	instructions := append([]llm.Message(nil), request.Messages[:instructionCount]...)
	current := append([]llm.Message(nil), request.Messages[instructionCount:]...)

	var prior []llm.Message
	var conversation *responsestate.Conversation
	if state.ConversationID != "" {
		loaded, err := r.responseState.LoadConversation(ctx, state.ConversationID)
		if err != nil {
			if errors.Is(err, responsestate.ErrNotFound) {
				return llm.Request{}, responseStatePlan{}, fmt.Errorf("conversation %q was not found", state.ConversationID)
			}
			return llm.Request{}, responseStatePlan{}, err
		}
		if !loaded.Continuable {
			return llm.Request{}, responseStatePlan{}, fmt.Errorf("conversation %q contains provider state that cannot be continued cross-protocol", state.ConversationID)
		}
		prior = loaded.Messages
		conversation = &loaded
	} else if state.PreviousResponseID != "" {
		record, err := r.responseState.LoadResponse(ctx, state.PreviousResponseID)
		if err != nil {
			if errors.Is(err, responsestate.ErrNotFound) {
				return llm.Request{}, responseStatePlan{}, fmt.Errorf("previous_response_id %q was not found", state.PreviousResponseID)
			}
			return llm.Request{}, responseStatePlan{}, err
		}
		if !record.Continuable {
			return llm.Request{}, responseStatePlan{}, fmt.Errorf("previous_response_id %q contains provider state that cannot be continued cross-protocol", state.PreviousResponseID)
		}
		prior = record.Messages
	}

	request.Messages = make([]llm.Message, 0, len(instructions)+len(prior)+len(current))
	request.Messages = append(request.Messages, instructions...)
	request.Messages = append(request.Messages, prior...)
	request.Messages = append(request.Messages, current...)
	request.ResponseState = nil

	history := make([]llm.Message, 0, len(prior)+len(current)+1)
	history = append(history, prior...)
	history = append(history, current...)
	history = boundStateHistory(history)
	return request, responseStatePlan{state: state, history: history, conversation: conversation}, nil
}

func (r *Runtime) persistResponsesState(ctx context.Context, plan responseStatePlan, response llm.Response) error {
	if plan.state == nil {
		return nil
	}
	response.ID = NormalizeResponsesID(response.ID)
	message, continuable := responseStateAssistantMessage(response.Content)
	history := append([]llm.Message(nil), plan.history...)
	if len(message.Content) != 0 {
		history = append(history, message)
	}
	history = boundStateHistory(history)
	if plan.conversation != nil {
		conversation := *plan.conversation
		conversation.Messages = history
		conversation.Continuable = continuable
		if err := r.responseState.SaveConversation(ctx, conversation); err != nil {
			return err
		}
	}
	if !plan.state.Store {
		return nil
	}
	payload, err := EncodeResponsesResponse(response)
	if err != nil {
		return err
	}
	status := "completed"
	if response.StopReason == llm.StopReasonMaxTokens {
		status = "incomplete"
	}
	retention := responsestate.DefaultRetention
	if plan.state.Background {
		retention = responsestate.BackgroundRetention
	}
	return r.responseState.SaveResponse(ctx, response.ID, responsestate.Record{
		Messages:    history,
		Continuable: continuable,
		Payload:     payload,
		Status:      status,
		ExpiresAt:   time.Now().Add(retention),
	})
}

// maxStateHistoryMessages bounds retained response/conversation history so
// long-running threads cost O(1) amortized per turn instead of re-copying an
// ever-growing transcript (O(T^2) total). The head message (system/developer
// instructions) is preserved; the tail keeps the most recent turns.
const maxStateHistoryMessages = 200

func boundStateHistory(history []llm.Message) []llm.Message {
	if len(history) <= maxStateHistoryMessages {
		return history
	}
	keep := make([]llm.Message, 0, maxStateHistoryMessages)
	keep = append(keep, history[0])
	keep = append(keep, history[len(history)-(maxStateHistoryMessages-1):]...)
	return keep
}

func responseStateAssistantMessage(content []llm.ContentBlock) (llm.Message, bool) {
	message := llm.Message{Role: llm.RoleAssistant}
	continuable := true
	for _, block := range content {
		switch block.(type) {
		case llm.TextBlock, llm.ToolCallBlock:
			message.Content = append(message.Content, block)
		case llm.ReasoningBlock, llm.WebSearchCallBlock:
			continuable = false
		default:
			continuable = false
		}
	}
	return message, continuable
}

func cloneStateMessages(messages []llm.Message) []llm.Message {
	result := make([]llm.Message, len(messages))
	for i, message := range messages {
		result[i] = message
		result[i].Content = append([]llm.ContentBlock(nil), message.Content...)
	}
	return result
}

func (s *memoryResponseStateStore) LoadConversation(_ context.Context, id string) (responsestate.Conversation, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	conversation, ok := s.conversations[id]
	if !ok {
		return responsestate.Conversation{}, responsestate.ErrNotFound
	}
	conversation.Messages = cloneStateMessages(conversation.Messages)
	conversation.Metadata = cloneConversationMetadata(conversation.Metadata)
	return conversation, nil
}

func (s *memoryResponseStateStore) SaveConversation(_ context.Context, conversation responsestate.Conversation) error {
	if conversation.ID == "" {
		return fmt.Errorf("conversation id must not be empty")
	}
	conversation.Messages = cloneStateMessages(conversation.Messages)
	conversation.Metadata = cloneConversationMetadata(conversation.Metadata)
	s.mu.Lock()
	s.conversations[conversation.ID] = conversation
	s.mu.Unlock()
	return nil
}

func (s *memoryResponseStateStore) DeleteConversation(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.conversations[id]; !ok {
		return responsestate.ErrNotFound
	}
	delete(s.conversations, id)
	return nil
}

func cloneConversationMetadata(metadata map[string]string) map[string]string {
	if len(metadata) == 0 {
		return nil
	}
	result := make(map[string]string, len(metadata))
	for key, value := range metadata {
		result[key] = value
	}
	return result
}

// ---- from runtime_state_stream.go ----
type responseStateStreamTool struct {
	id        string
	name      string
	initial   json.RawMessage
	arguments strings.Builder
}

type responseStateStreamAccumulator struct {
	responseID  string
	model       string
	usage       llm.Usage
	stopReason  llm.StopReason
	text        map[int]*strings.Builder
	tools       map[int]*responseStateStreamTool
	nonportable bool
}

func newResponseStateStreamAccumulator() *responseStateStreamAccumulator {
	return &responseStateStreamAccumulator{
		text:  make(map[int]*strings.Builder),
		tools: make(map[int]*responseStateStreamTool),
	}
}

func (a *responseStateStreamAccumulator) Observe(event llm.StreamEvent) error {
	switch event.Type {
	case llm.StreamEventResponseStart:
		a.responseID = event.ResponseID
		a.model = event.Model
	case llm.StreamEventContentStart:
		switch block := event.Block.(type) {
		case llm.TextBlock:
			var builder strings.Builder
			builder.WriteString(block.Text)
			a.text[event.Index] = &builder
		case llm.ReasoningBlock:
			a.nonportable = true
		default:
			a.nonportable = true
		}
	case llm.StreamEventTextDelta:
		builder := a.text[event.Index]
		if builder == nil {
			return fmt.Errorf("response state text delta for unopened block %d", event.Index)
		}
		builder.WriteString(event.TextDelta)
	case llm.StreamEventToolCallStart:
		block, ok := event.Block.(llm.ToolCallBlock)
		if !ok {
			return fmt.Errorf("response state tool start contains %T", event.Block)
		}
		a.tools[event.Index] = &responseStateStreamTool{
			id:      block.ID,
			name:    block.Name,
			initial: append(json.RawMessage(nil), block.Arguments...),
		}
	case llm.StreamEventToolCallDelta:
		tool := a.tools[event.Index]
		if tool == nil || event.ToolCallDelta == nil {
			return fmt.Errorf("response state tool delta for unopened block %d", event.Index)
		}
		tool.arguments.WriteString(event.ToolCallDelta.ArgumentsDelta)
	case llm.StreamEventUsage:
		if event.Usage != nil {
			a.usage = *event.Usage
		}
	case llm.StreamEventResponseStop:
		a.stopReason = event.StopReason
	case llm.StreamEventReasoningDelta:
		a.nonportable = true
	}
	return nil
}

func (a *responseStateStreamAccumulator) Persist(ctx context.Context, runtime *Runtime, plan responseStatePlan) error {
	if plan.state == nil {
		return nil
	}
	if a.responseID == "" {
		return fmt.Errorf("streamed response state is missing response id")
	}
	indexSet := make(map[int]struct{}, len(a.text)+len(a.tools))
	for index := range a.text {
		indexSet[index] = struct{}{}
	}
	for index := range a.tools {
		indexSet[index] = struct{}{}
	}
	indexes := make([]int, 0, len(indexSet))
	for index := range indexSet {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)

	content := make([]llm.ContentBlock, 0, len(indexes))
	for _, index := range indexes {
		if text := a.text[index]; text != nil {
			content = append(content, llm.TextBlock{Text: text.String()})
			continue
		}
		tool := a.tools[index]
		arguments := json.RawMessage(tool.arguments.String())
		if len(arguments) == 0 {
			arguments = append(json.RawMessage(nil), tool.initial...)
		}
		if len(arguments) == 0 {
			arguments = json.RawMessage(`{}`)
		}
		if !json.Valid(arguments) {
			return fmt.Errorf("streamed response state tool %q has invalid arguments", tool.name)
		}
		content = append(content, llm.ToolCallBlock{
			ID:        tool.id,
			Name:      tool.name,
			Arguments: arguments,
		})
	}
	if a.nonportable {
		content = append(content, llm.ReasoningBlock{})
	}
	if a.stopReason == "" {
		return fmt.Errorf("streamed response state is missing stop reason")
	}
	return runtime.persistResponsesState(ctx, plan, llm.Response{
		ID:                 a.responseID,
		PreviousResponseID: plan.state.PreviousResponseID,
		ConversationID:     plan.state.ConversationID,
		Model:              a.model,
		Content:            content,
		StopReason:         a.stopReason,
		Usage:              a.usage,
	})
}

// ---- from runtime_stream.go ----
func (r *Runtime) OpenAIChatToAnthropicStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolAnthropic {
		return provider.UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Anthropic", target.ID)
	}

	request, err := DecodeChatRequest(body)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, options, err := OpenAIToAnthropicStreamRequest(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, err
	}
	encoded, err := EncodeMessagesRequest(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}

	response, err := r.client.Stream(ctx, target, provider.UpstreamCallRequest{
		Method: http.MethodPost,
		Path:   "/v1/messages",
		Header: httpHeaderToMap(streamRequestHeaders(header)),
		Body:   encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}

	translated := translateStream(response.Body, func(source io.Reader, sink io.Writer) error {
		encoder := NewChatStreamEncoder(sink, options.IncludeUsage)
		return DecodeMessagesStream(source, func(event llm.StreamEvent) error {
			if err := AnthropicToOpenAIStreamEvent(event); err != nil {
				return err
			}
			return encoder.Encode(event)
		})
	})
	primed, err := primeStream(translated)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapResponse(err)
	}
	response.Body = primed
	response.Header = httpHeaderToMap(translatedStreamHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

func (r *Runtime) AnthropicMessagesToOpenAIStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return provider.UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not OpenAI-compatible", target.ID)
	}

	request, err := DecodeMessagesRequest(body)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = AnthropicToOPENAISTREAMREQUEST(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, err
	}
	encoded, err := EncodeChatRequest(request)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}

	response, err := r.client.Stream(ctx, target, provider.UpstreamCallRequest{
		Method: http.MethodPost,
		Path:   "/v1/chat/completions",
		Header: httpHeaderToMap(streamRequestHeaders(header)),
		Body:   encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}

	translated := translateStream(response.Body, func(source io.Reader, sink io.Writer) error {
		encoder := NewMessagesStreamEncoder(sink)
		return DecodeChatStream(source, func(event llm.StreamEvent) error {
			if err := OpenAIToAnthropicStreamEvent(event); err != nil {
				return err
			}
			return encoder.Encode(event)
		})
	})
	primed, err := primeStream(translated)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapResponse(err)
	}
	response.Body = primed
	response.Header = httpHeaderToMap(translatedStreamHeaders(mapToHTTPHeader(response.Header)))
	return response, nil
}

func translateStream(source io.ReadCloser, transform func(io.Reader, io.Writer) error) io.ReadCloser {
	reader, writer := io.Pipe()
	go func() {
		defer source.Close()
		err := transform(source, writer)
		_ = writer.CloseWithError(err)
	}()
	return reader
}

func primeStream(body io.ReadCloser) (io.ReadCloser, error) {
	buffer := make([]byte, 32<<10)
	for {
		n, err := body.Read(buffer)
		if n > 0 {
			prefix := append([]byte(nil), buffer[:n]...)
			return &prefixedReadCloser{
				Reader: io.MultiReader(bytes.NewReader(prefix), body),
				Closer: body,
			}, nil
		}
		if err != nil {
			_ = body.Close()
			return nil, err
		}
	}
}

type prefixedReadCloser struct {
	io.Reader
	io.Closer
}

func streamRequestHeaders(source http.Header) http.Header {
	header := source.Clone()
	header.Set("Accept", "text/event-stream")
	return header
}

func translatedStreamHeaders(source http.Header) http.Header {
	header := make(http.Header)
	for _, key := range []string{
		"Retry-After",
		"X-Request-ID",
		"RateLimit-Limit",
		"RateLimit-Remaining",
		"RateLimit-Reset",
		"X-RateLimit-Limit",
		"X-RateLimit-Remaining",
		"X-RateLimit-Reset",
	} {
		if value := source.Get(key); value != "" {
			header.Set(key, value)
		}
	}
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	return header
}
