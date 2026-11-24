package handler

import (
	"context"
	"fmt"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"io"
	"net/http"
)

func (r *Runtime) AnthropicMessagesToGeminiStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}
	request, err := DecodeMessagesRequest(body)
	if err != nil {
		return UpstreamStreamResponse{}, WrapRequest(err)
	}
	request.Model = model
	request, err = AnthropicToGeminiStreamRequest(request)
	if err != nil {
		return UpstreamStreamResponse{}, err
	}
	encoded, err := EncodeGenerateContentRequest(request)
	if err != nil {
		return UpstreamStreamResponse{}, WrapRequest(err)
	}
	path, err := StreamGenerateContentPath(model)
	if err != nil {
		return UpstreamStreamResponse{}, WrapRequest(err)
	}
	response, err := r.client.Stream(ctx, target, UpstreamCallRequest{
		Method:   http.MethodPost,
		Path:     path,
		RawQuery: "alt=sse",
		Header:   streamRequestHeaders(header),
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
		return UpstreamStreamResponse{}, WrapResponse(err)
	}
	response.Body = primed
	response.Header = translatedStreamHeaders(response.Header)
	return response, nil
}

func (r *Runtime) GeminiStreamGenerateContentToAnthropic(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolAnthropic {
		return UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Anthropic", target.ID)
	}
	request, err := DecodeGenerateContentRequest(body)
	if err != nil {
		return UpstreamStreamResponse{}, WrapRequest(err)
	}
	request.Model = model
	request, err = GeminiToAnthropicStreamRequest(request)
	if err != nil {
		return UpstreamStreamResponse{}, err
	}
	encoded, err := EncodeMessagesRequest(request)
	if err != nil {
		return UpstreamStreamResponse{}, WrapRequest(err)
	}
	response, err := r.client.Stream(ctx, target, UpstreamCallRequest{
		Method: http.MethodPost,
		Path:   "/v1/messages",
		Header: streamRequestHeaders(header),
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
		return UpstreamStreamResponse{}, WrapResponse(err)
	}
	response.Body = primed
	response.Header = translatedStreamHeaders(response.Header)
	return response, nil
}
