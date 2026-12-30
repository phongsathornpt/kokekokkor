package handler

// runtime.dispatch.handler.go — per-direction translation entry points
// used by the protocol handlers: buffered and streaming attempts that
// translate a request, call the upstream, and translate the reply back.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/translate"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
)

const (
	maxBackgroundJobs            = 64
	backgroundStatusWriteTimeout = 5 * time.Second
)

type Runtime struct {
	client provider.UpstreamClient
	// responseState is the application service, not the store behind it: the
	// handler decides what to keep, the service owns reading and writing it.
	responseState  *usecase.ResponseStateService
	logger         *slog.Logger
	backgroundMu   sync.Mutex
	background     map[string]backgroundJob
	backgroundSem  chan struct{}
	backgroundWg   sync.WaitGroup
	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc
}

// New builds the translation runtime. A nil state service selects the in-memory
// fallback that a database-less deployment uses; the caller supplies the service
// so this layer never holds the underlying store.
func New(logger *slog.Logger, client provider.UpstreamClient, responseState ...*usecase.ResponseStateService) *Runtime {
	var state *usecase.ResponseStateService
	if len(responseState) != 0 {
		state = responseState[0]
	}
	if state == nil {
		state = usecase.NewResponseStateService(nil)
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	return &Runtime{
		client:         client,
		responseState:  state,
		logger:         logger,
		background:     make(map[string]backgroundJob),
		backgroundSem:  make(chan struct{}, maxBackgroundJobs),
		shutdownCtx:    shutdownCtx,
		shutdownCancel: shutdownCancel,
	}
}

// Close cancels active background response jobs and waits for them to exit.
func (r *Runtime) Close() error {
	if r == nil {
		return nil
	}
	if r.shutdownCancel != nil {
		r.shutdownCancel()
	}
	r.backgroundMu.Lock()
	for id, job := range r.background {
		job.cancel()
		delete(r.background, id)
	}
	r.backgroundMu.Unlock()
	r.backgroundWg.Wait()
	return nil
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
	request, err = translate.OpenAIToAnthropicRequest(request)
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
	canonical, err = translate.AnthropicToOpenAIResponse(canonical)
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
	request, err = translate.AnthropicToOpenAIRequest(request)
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
	canonical, err = translate.OpenAIToAnthropicResponse(canonical)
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

// translatedHeaders copies the upstream headers worth forwarding onto a
// translated (non-streaming) response. The header set and the X-Request-ID
// rename live in routing.handler.go; only Content-Type differs between the
// buffered and streaming variants.
func translatedHeaders(source http.Header) http.Header {
	header := make(http.Header)
	CopyPassthroughHeaders(header, source)
	header.Set("Content-Type", "application/json")
	return header
}
func (r *Runtime) AnthropicMessagesToGemini(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return provider.UpstreamCallResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}
	request, err := DecodeMessagesRequest(body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = translate.AnthropicToGeminiRequest(request)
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
	canonical, err = translate.GeminiToAnthropicResponse(canonical)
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
	request, err = translate.GeminiToAnthropicRequest(request)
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
	canonical, err = translate.AnthropicToGeminiResponse(canonical)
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
func (r *Runtime) AnthropicMessagesToGeminiStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return provider.UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}
	request, err := DecodeMessagesRequest(body)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = translate.AnthropicToGeminiStreamRequest(request)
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
			if err := translate.GeminiToAnthropicStreamEvent(event); err != nil {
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
	request, err = translate.GeminiToAnthropicStreamRequest(request)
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
			if err := translate.AnthropicToGeminiStreamEvent(event); err != nil {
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
	size := estimateStreamEventBytes(event)
	if size > maxBufferedResponsesBytes-b.bytes {
		return fmt.Errorf("buffered Responses stream exceeds %d bytes", maxBufferedResponsesBytes)
	}
	b.events = append(b.events, event)
	b.bytes += size
	return nil
}

// estimateStreamEventBytes approximates the JSON-encoded size of a StreamEvent
// without allocating a marshaled buffer per streamed token.
func estimateStreamEventBytes(event llm.StreamEvent) int {
	n := 64 + len(event.Type) + len(event.ResponseID) + len(event.Model) +
		len(event.TextDelta) + len(event.AudioDelta) + len(event.AudioMediaType) +
		len(event.ReasoningDelta) + len(event.StopReason) + len(event.StopSequence)
	if event.ToolCallDelta != nil {
		n += 32 + len(event.ToolCallDelta.ID) + len(event.ToolCallDelta.Name) + len(event.ToolCallDelta.ArgumentsDelta)
	}
	if event.Usage != nil {
		n += 96
	}
	if event.Error != nil {
		n += 32 + len(event.Error.Code) + len(event.Error.Message) + estimateRawMapBytes(event.Error.Metadata)
	}
	n += estimateRawMapBytes(event.Metadata)
	if event.Block != nil {
		n += estimateContentBlockBytes(event.Block)
	}
	return n
}

func estimateRawMapBytes(m map[string]json.RawMessage) int {
	n := 0
	for k, v := range m {
		n += len(k) + len(v) + 6
	}
	return n
}

func estimateContentBlockBytes(block llm.ContentBlock) int {
	switch b := block.(type) {
	case llm.TextBlock:
		n := 24 + len(b.Text)
		for _, c := range b.Citations {
			n += 32 + len(c.URL) + len(c.Title)
		}
		return n
	case llm.ReasoningBlock:
		return 24 + len(b.Text) + len(b.Signature) + len(b.RedactedData) + estimateRawMapBytes(b.Metadata)
	case llm.ToolCallBlock:
		return 32 + len(b.ID) + len(b.Name) + len(b.Arguments)
	case llm.ImageBlock:
		return 32 + len(b.Source.MediaType) + len(b.Source.Data) + len(b.Source.URL) + len(b.Source.FileID) + len(b.AltText)
	case llm.DocumentBlock:
		return 32 + len(b.Source.MediaType) + len(b.Source.Data) + len(b.Source.URL) + len(b.Source.FileID) + len(b.Name) + len(b.Context)
	case llm.ToolResultBlock:
		n := 32 + len(b.ToolCallID) + len(b.Name)
		for _, nested := range b.Content {
			n += estimateContentBlockBytes(nested)
		}
		return n
	case llm.WebSearchCallBlock:
		n := 24
		for _, q := range b.Queries {
			n += len(q) + 4
		}
		return n
	case llm.AudioBlock:
		return 24 + len(b.MediaType)
	default:
		return 64
	}
}
func (b *responsesEventBuffer) Events() []llm.StreamEvent {
	return b.events
}
func (r *Runtime) OpenAIChatToGemini(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return provider.UpstreamCallResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}

	request, err := DecodeChatRequest(body)
	if err != nil {
		return provider.UpstreamCallResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = translate.OpenAIToGeminiRequest(request)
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
	canonical, err = translate.GeminiToOpenAIResponse(canonical)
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
	request, err = translate.GeminiToOpenAIRequest(request)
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
	canonical, err = translate.OpenAIToGeminiResponse(canonical)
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
	request, err = translate.ResponsesToGeminiRequest(request)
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
		canonical, err = translate.GeminiToResponsesResponse(canonical)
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
func (r *Runtime) OpenAIChatToGeminiStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return provider.UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}
	request, err := DecodeChatRequest(body)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, options, err := translate.OpenAIToGeminiStreamRequest(request)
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
			if err := translate.GeminiToOpenAIStreamEvent(event); err != nil {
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
	request, options, err := translate.ResponsesToGeminiStreamRequest(request)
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
		var stateAccumulator *responseStateStreamAccumulator
		if statePlan.state != nil && (statePlan.state.Store || statePlan.conversation != nil) {
			stateAccumulator = newResponseStateStreamAccumulator()
		}
		if !options.BufferRefusals {
			return DecodeGenerateContentStream(source, func(event llm.StreamEvent) error {
				if err := translate.GeminiToResponsesStreamEvent(event); err != nil {
					return err
				}
				if stateAccumulator != nil {
					if err := stateAccumulator.Observe(event); err != nil {
						return err
					}
					if event.Type == llm.StreamEventResponseStop {
						if err := stateAccumulator.Persist(ctx, r, statePlan); err != nil {
							return err
						}
					}
				}
				return encoder.Encode(event)
			})
		}
		var buffer responsesEventBuffer
		if err := DecodeGenerateContentStream(source, func(event llm.StreamEvent) error {
			if err := translate.GeminiToResponsesBufferedStreamEvent(event); err != nil {
				return err
			}
			if err := buffer.Append(event); err != nil {
				return err
			}
			if stateAccumulator != nil {
				if err := stateAccumulator.Observe(event); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		events := buffer.Events()
		if stateAccumulator != nil {
			if err := stateAccumulator.Persist(ctx, r, statePlan); err != nil {
				return err
			}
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
	request, err = translate.GeminiToOPENAISTREAMREQUEST(request)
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
			if err := translate.OpenAIToGeminiStreamEvent(event); err != nil {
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
	request, err = translate.ResponsesToAnthropicRequest(request)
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
		canonical, err = translate.AnthropicToResponsesResponse(canonical)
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
	request, options, err := translate.ResponsesToAnthropicStreamRequest(request)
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
		var stateAccumulator *responseStateStreamAccumulator
		if statePlan.state != nil && (statePlan.state.Store || statePlan.conversation != nil) {
			stateAccumulator = newResponseStateStreamAccumulator()
		}
		if !options.BufferRefusals {
			return DecodeMessagesStream(source, func(event llm.StreamEvent) error {
				if err := translate.AnthropicToResponsesStreamEvent(event); err != nil {
					return err
				}
				if stateAccumulator != nil {
					if err := stateAccumulator.Observe(event); err != nil {
						return err
					}
					if event.Type == llm.StreamEventResponseStop {
						if err := stateAccumulator.Persist(ctx, r, statePlan); err != nil {
							return err
						}
					}
				}
				return encoder.Encode(event)
			})
		}
		var buffer responsesEventBuffer
		if err := DecodeMessagesStream(source, func(event llm.StreamEvent) error {
			if err := translate.AnthropicToResponsesBufferedStreamEvent(event); err != nil {
				return err
			}
			if err := buffer.Append(event); err != nil {
				return err
			}
			if stateAccumulator != nil {
				if err := stateAccumulator.Observe(event); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		events := buffer.Events()
		if stateAccumulator != nil {
			if err := stateAccumulator.Persist(ctx, r, statePlan); err != nil {
				return err
			}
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
func (r *Runtime) OpenAIChatToAnthropicStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (provider.UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolAnthropic {
		return provider.UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Anthropic", target.ID)
	}

	request, err := DecodeChatRequest(body)
	if err != nil {
		return provider.UpstreamStreamResponse{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, options, err := translate.OpenAIToAnthropicStreamRequest(request)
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
			if err := translate.AnthropicToOpenAIStreamEvent(event); err != nil {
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
	request, err = translate.AnthropicToOPENAISTREAMREQUEST(request)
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
			if err := translate.OpenAIToAnthropicStreamEvent(event); err != nil {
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
	bufferPtr := flushCopyBufferPool.Get().(*[]byte)
	defer flushCopyBufferPool.Put(bufferPtr)
	buffer := *bufferPtr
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

// translatedStreamHeaders is translatedHeaders for an SSE response.
func translatedStreamHeaders(source http.Header) http.Header {
	header := make(http.Header)
	CopyPassthroughHeaders(header, source)
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	return header
}
