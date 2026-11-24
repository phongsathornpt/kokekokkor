package handler

import (
	"context"
	"fmt"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"io"
	"net/http"
)

func (r *Runtime) OpenAIResponsesToAnthropicStream(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (UpstreamStreamResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolAnthropic {
		return UpstreamStreamResponse{}, fmt.Errorf("translation target %q is not Anthropic", target.ID)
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
	request, options, err := ResponsesToAnthropicStreamRequest(request)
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
		return UpstreamStreamResponse{}, WrapResponse(err)
	}
	response.Body = primed
	response.Header = translatedStreamHeaders(response.Header)
	return response, nil
}
