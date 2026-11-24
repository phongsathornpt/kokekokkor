package handler

import (
	"bytes"
	"context"
	"fmt"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"io"
	"net/http"
)

func (r *Runtime) OpenAIChatToAnthropicStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolAnthropic {
		return UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Anthropic", target.ID)
	}

	request, err := DecodeChatRequest(body)
	if err != nil {
		return UpstreamStreamResponse{}, WrapRequest(err)
	}
	request.Model = model
	request, options, err := OpenAIToAnthropicStreamRequest(request)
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
		return UpstreamStreamResponse{}, WrapResponse(err)
	}
	response.Body = primed
	response.Header = translatedStreamHeaders(response.Header)
	return response, nil
}

func (r *Runtime) AnthropicMessagesToOpenAIStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not OpenAI-compatible", target.ID)
	}

	request, err := DecodeMessagesRequest(body)
	if err != nil {
		return UpstreamStreamResponse{}, WrapRequest(err)
	}
	request.Model = model
	request, err = AnthropicToOpenAIStreamRequest(request)
	if err != nil {
		return UpstreamStreamResponse{}, err
	}
	encoded, err := EncodeChatRequest(request)
	if err != nil {
		return UpstreamStreamResponse{}, WrapRequest(err)
	}

	response, err := r.client.Stream(ctx, target, UpstreamCallRequest{
		Method: http.MethodPost,
		Path:   "/v1/chat/completions",
		Header: streamRequestHeaders(header),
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
		return UpstreamStreamResponse{}, WrapResponse(err)
	}
	response.Body = primed
	response.Header = translatedStreamHeaders(response.Header)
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
