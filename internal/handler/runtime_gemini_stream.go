package handler

import (
	"context"
	"fmt"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"io"
	"net/http"
)

func (r *Runtime) OpenAIChatToGeminiStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}
	request, err := DecodeChatRequest(body)
	if err != nil {
		return UpstreamStreamResponse{}, WrapRequest(err)
	}
	request.Model = model
	request, options, err := OpenAIToGeminiStreamRequest(request)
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
		return UpstreamStreamResponse{}, WrapResponse(err)
	}
	response.Body = primed
	response.Header = translatedStreamHeaders(response.Header)
	return response, nil
}

func (r *Runtime) OpenAIResponsesToGeminiStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}
	request, err := DecodeResponsesRequest(body)
	if err != nil {
		return UpstreamStreamResponse{}, WrapRequest(err)
	}
	request.Model = model
	request, statePlan, err := r.resolveResponsesState(ctx, request)
	if err != nil {
		return UpstreamStreamResponse{}, WrapRequest(err)
	}
	request, options, err := ResponsesToGeminiStreamRequest(request)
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
		return UpstreamStreamResponse{}, WrapResponse(err)
	}
	response.Body = primed
	response.Header = translatedStreamHeaders(response.Header)
	return response, nil
}

func (r *Runtime) GeminiStreamGenerateContentToOpenAI(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not OpenAI-compatible", target.ID)
	}
	request, err := DecodeGenerateContentRequest(body)
	if err != nil {
		return UpstreamStreamResponse{}, WrapRequest(err)
	}
	request.Model = model
	request, err = GeminiToOpenAIStreamRequest(request)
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
		return UpstreamStreamResponse{}, WrapResponse(err)
	}
	response.Body = primed
	response.Header = translatedStreamHeaders(response.Header)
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
