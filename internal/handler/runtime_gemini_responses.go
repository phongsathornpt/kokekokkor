package handler

import (
	"context"
	"fmt"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"net/http"
)

func (r *Runtime) OpenAIResponsesToGemini(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return UpstreamCallResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}

	request, err := DecodeResponsesRequest(body)
	if err != nil {
		return UpstreamCallResponse{}, WrapRequest(err)
	}
	request.Model = model
	request, statePlan, err := r.resolveResponsesState(ctx, request)
	if err != nil {
		return UpstreamCallResponse{}, WrapRequest(err)
	}
	request, err = ResponsesToGeminiRequest(request)
	if err != nil {
		return UpstreamCallResponse{}, err
	}
	encoded, err := EncodeGenerateContentRequest(request)
	if err != nil {
		return UpstreamCallResponse{}, WrapRequest(err)
	}
	path, err := GenerateContentPath(model)
	if err != nil {
		return UpstreamCallResponse{}, WrapRequest(err)
	}

	work := func(workCtx context.Context) (UpstreamCallResponse, llm.Response, error) {
		response, err := r.client.Do(workCtx, target, UpstreamCallRequest{
			Method: http.MethodPost,
			Path:   path,
			Header: header,
			Body:   encoded,
		})
		if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
			return response, llm.Response{}, err
		}

		canonical, err := DecodeGenerateContentResponse(response.Body)
		if err != nil {
			return UpstreamCallResponse{}, llm.Response{}, WrapResponse(err)
		}
		canonical, err = GeminiToResponsesResponse(canonical)
		if err != nil {
			return UpstreamCallResponse{}, llm.Response{}, WrapResponse(err)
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
		return UpstreamCallResponse{}, WrapResponse(err)
	}
	encodedResponse, err := EncodeResponsesResponse(canonical)
	if err != nil {
		return UpstreamCallResponse{}, WrapResponse(err)
	}
	response.Body = encodedResponse
	response.Header = translatedHeaders(response.Header)
	return response, nil
}
