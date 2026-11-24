package handler

import (
	"context"
	"fmt"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/domain/responsestate"
	"io"
	"log/slog"
	"net/http"
	"sync"
)

type Runtime struct {
	client        UpstreamClient
	responseState responsestate.Store
	logger        *slog.Logger
	backgroundMu  sync.Mutex
	background    map[string]backgroundJob
}

func New(logger *slog.Logger, client UpstreamClient) *Runtime {
	return NewWithResponseStateStore(logger, client, newMemoryResponseStateStore())
}

func NewWithResponseStateStore(logger *slog.Logger, client UpstreamClient, responseState responsestate.Store) *Runtime {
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

func (r *Runtime) OpenAIChatToAnthropic(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolAnthropic {
		return UpstreamCallResponse{}, fmt.Errorf("translation target %q is not Anthropic", target.ID)
	}

	request, err := DecodeChatRequest(body)
	if err != nil {
		return UpstreamCallResponse{}, WrapRequest(err)
	}
	request.Model = model
	request, err = OpenAIToAnthropicRequest(request)
	if err != nil {
		return UpstreamCallResponse{}, err
	}
	encoded, err := EncodeMessagesRequest(request)
	if err != nil {
		return UpstreamCallResponse{}, WrapRequest(err)
	}

	response, err := r.client.Do(ctx, target, UpstreamCallRequest{
		Method: http.MethodPost,
		Path:   "/v1/messages",
		Header: header,
		Body:   encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}

	canonical, err := DecodeMessagesResponse(response.Body)
	if err != nil {
		return UpstreamCallResponse{}, WrapResponse(err)
	}
	canonical, err = AnthropicToOpenAIResponse(canonical)
	if err != nil {
		return UpstreamCallResponse{}, WrapResponse(err)
	}
	encodedResponse, err := EncodeChatResponse(canonical)
	if err != nil {
		return UpstreamCallResponse{}, WrapResponse(err)
	}
	response.Body = encodedResponse
	response.Header = translatedHeaders(response.Header)
	return response, nil
}

func (r *Runtime) AnthropicMessagesToOpenAI(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return UpstreamCallResponse{}, fmt.Errorf("translation target %q is not OpenAI-compatible", target.ID)
	}

	request, err := DecodeMessagesRequest(body)
	if err != nil {
		return UpstreamCallResponse{}, WrapRequest(err)
	}
	request.Model = model
	request, err = AnthropicToOpenAIRequest(request)
	if err != nil {
		return UpstreamCallResponse{}, err
	}
	encoded, err := EncodeChatRequest(request)
	if err != nil {
		return UpstreamCallResponse{}, WrapRequest(err)
	}

	response, err := r.client.Do(ctx, target, UpstreamCallRequest{
		Method: http.MethodPost,
		Path:   "/v1/chat/completions",
		Header: header,
		Body:   encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}

	canonical, err := DecodeChatResponse(response.Body)
	if err != nil {
		return UpstreamCallResponse{}, WrapResponse(err)
	}
	canonical, err = OpenAIToAnthropicResponse(canonical)
	if err != nil {
		return UpstreamCallResponse{}, WrapResponse(err)
	}
	encodedResponse, err := EncodeMessagesResponse(canonical)
	if err != nil {
		return UpstreamCallResponse{}, WrapResponse(err)
	}
	response.Body = encodedResponse
	response.Header = translatedHeaders(response.Header)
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
