package handler

import (
	"context"
	"fmt"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"net/http"
)

func (r *Runtime) OpenAIChatToGemini(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return UpstreamCallResponse{}, fmt.Errorf("translation target %q is not Gemini", target.ID)
	}

	request, err := DecodeChatRequest(body)
	if err != nil {
		return UpstreamCallResponse{}, WrapRequest(err)
	}
	request.Model = model
	request, err = OpenAIToGeminiRequest(request)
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

	response, err := r.client.Do(ctx, target, UpstreamCallRequest{
		Method: http.MethodPost,
		Path:   path,
		Header: header,
		Body:   encoded,
	})
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}

	canonical, err := DecodeGenerateContentResponse(response.Body)
	if err != nil {
		return UpstreamCallResponse{}, WrapResponse(err)
	}
	canonical, err = GeminiToOpenAIResponse(canonical)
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

func (r *Runtime) GeminiGenerateContentToOpenAI(ctx context.Context, target provider.Target, model string, header http.Header, body []byte) (UpstreamCallResponse, error) {
	if target.EffectiveProtocol() != provider.ProtocolOpenAI {
		return UpstreamCallResponse{}, fmt.Errorf("translation target %q is not OpenAI-compatible", target.ID)
	}

	request, err := DecodeGenerateContentRequest(body)
	if err != nil {
		return UpstreamCallResponse{}, WrapRequest(err)
	}
	request.Model = model
	request, err = GeminiToOpenAIRequest(request)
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
	canonical, err = OpenAIToGeminiResponse(canonical)
	if err != nil {
		return UpstreamCallResponse{}, WrapResponse(err)
	}
	encodedResponse, err := EncodeGenerateContentResponse(canonical)
	if err != nil {
		return UpstreamCallResponse{}, WrapResponse(err)
	}
	response.Body = encodedResponse
	response.Header = translatedHeaders(response.Header)
	return response, nil
}
