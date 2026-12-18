// Package translate holds the pure canonical IR mapping between protocol
// dialects. It depends only on internal/domain/llm: no net/http, no
// persistence, no routing. Callers (internal/handler) hand in llm.Request,
// llm.Response, and llm.StreamEvent values and receive translated values back.
//
// Everything here is a pure function over the canonical domain model. A
// translation that cannot be expressed losslessly returns a
// llm.CompatibilityError wrapping llm.ErrUnsupported; nothing is silently
// dropped or approximated.
package translate

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
)

func AnthropicToGeminiRequest(request llm.Request) (llm.Request, error) {
	metadata := cloneMetadata(request.Metadata)
	if err := consumeStreaming(metadata); err != nil {
		return llm.Request{}, err
	}
	if err := rejectMetadata(metadata); err != nil {
		return llm.Request{}, err
	}
	if request.Reasoning != nil {
		return llm.Request{}, unsupported("thinking", "Anthropic thinking controls are not translated to Gemini yet")
	}
	if err := rejectNestedMetadata(request); err != nil {
		return llm.Request{}, err
	}
	seenNonSystem := false
	for i, message := range request.Messages {
		if message.Role == llm.RoleSystem {
			if seenNonSystem {
				return llm.Request{}, unsupported("system message order", "Gemini systemInstruction cannot preserve interleaved system messages")
			}
			for _, block := range message.Content {
				if _, ok := block.(llm.TextBlock); !ok {
					return llm.Request{}, unsupported("system content", fmt.Sprintf("system message %d contains non-text content", i))
				}
			}
		} else {
			seenNonSystem = true
		}
		for _, block := range message.Content {
			if err := checkAnthropicBlockForGemini(block); err != nil {
				return llm.Request{}, err
			}
		}
	}
	request.Metadata = nil
	return request, nil
}

func GeminiToAnthropicRequest(request llm.Request) (llm.Request, error) {
	if err := rejectMetadata(request.Metadata); err != nil {
		return llm.Request{}, err
	}
	reasoning, err := geminiReasoningToPortable(request.Reasoning)
	if err != nil {
		return llm.Request{}, err
	}
	request.Reasoning, err = openAIReasoningToAnthropic(reasoning)
	if err != nil {
		return llm.Request{}, err
	}
	if err := rejectNestedMetadata(request); err != nil {
		return llm.Request{}, err
	}
	for _, tool := range request.Tools {
		if tool.Kind == llm.ToolKindWebSearch {
			return llm.Request{}, unsupported("web search", "target protocol cannot preserve Gemini Google Search tool semantics")
		}
	}
	for _, message := range request.Messages {
		for _, block := range message.Content {
			switch value := block.(type) {
			case llm.ReasoningBlock:
				return llm.Request{}, unsupported("thinking", "Gemini thought parts cannot yet be represented in Anthropic Messages")
			case llm.ImageBlock:
				if value.Source.Type != llm.MediaSourceBase64 {
					return llm.Request{}, unsupported("file image", "Gemini fileData images cannot be forwarded to Anthropic losslessly")
				}
			case llm.DocumentBlock:
				if value.Source.Type != llm.MediaSourceBase64 {
					return llm.Request{}, unsupported("document", "Gemini fileData documents cannot be forwarded to Anthropic losslessly")
				}
			}
		}
	}
	request.Metadata = nil
	return request, nil
}

func AnthropicToGeminiResponse(response llm.Response) (llm.Response, error) {
	return portableGeminiAnthropicResponse(response, "Anthropic", true)
}

func GeminiToAnthropicResponse(response llm.Response) (llm.Response, error) {
	return portableGeminiAnthropicResponse(response, "Gemini", false)
}

func portableGeminiAnthropicResponse(response llm.Response, source string, allowReasoning bool) (llm.Response, error) {
	if err := rejectMetadata(response.Metadata); err != nil {
		return llm.Response{}, err
	}
	if err := rejectMetadata(response.Usage.Metadata); err != nil {
		return llm.Response{}, err
	}
	if response.StopReason == llm.StopReasonUnknown {
		return llm.Response{}, unsupported("stop reason", source+" stop reason has no portable mapping")
	}
	for _, block := range response.Content {
		switch value := block.(type) {
		case llm.TextBlock:
			if len(value.Citations) != 0 {
				return llm.Response{}, unsupported("citations", source+" URL citations cannot be represented portably")
			}
		case llm.ToolCallBlock:
		case llm.ReasoningBlock:
			if !allowReasoning {
				return llm.Response{}, unsupported("thinking", source+" reasoning/thought output is not translated yet")
			}
			if value.RedactedData != "" {
				return llm.Response{}, unsupported("redacted_thinking", "opaque redacted reasoning cannot be mapped to Gemini thought parts")
			}
			if len(value.Metadata) != 0 {
				return llm.Response{}, unsupported("reasoning metadata", "thinking blocks contain provider-specific metadata")
			}
		default:
			return llm.Response{}, unsupported("response content", fmt.Sprintf("%s block %T cannot be represented portably", source, block))
		}
	}
	response.Metadata = nil
	response.Usage.Metadata = nil
	return response, nil
}

func checkAnthropicBlockForGemini(block llm.ContentBlock) error {
	switch value := block.(type) {
	case llm.ImageBlock:
		if value.Source.Type != llm.MediaSourceBase64 {
			return unsupported("image", "Gemini translation currently accepts only inline base64 images")
		}
	case llm.DocumentBlock:
		if value.Source.Type != llm.MediaSourceBase64 {
			return unsupported("document", "Gemini translation currently accepts only inline base64 documents")
		}
	case llm.ReasoningBlock:
		return unsupported("thinking", "Anthropic thinking blocks cannot yet be translated to Gemini")
	case llm.ToolCallBlock:
		var object map[string]json.RawMessage
		if json.Unmarshal(value.Arguments, &object) != nil || object == nil {
			return unsupported("tool arguments", "Gemini function-call args must be a JSON object")
		}
	case llm.ToolResultBlock:
		if len(value.Content) != 1 {
			return unsupported("tool result", "Gemini function responses currently require one text block")
		}
		if _, ok := value.Content[0].(llm.TextBlock); !ok {
			return unsupported("tool result", "Gemini function responses currently require text content")
		}
	}
	return nil
}

func AnthropicToGeminiStreamRequest(request llm.Request) (llm.Request, error) {
	metadata := cloneMetadata(request.Metadata)
	if err := requireStreaming(metadata); err != nil {
		return llm.Request{}, err
	}
	metadata["stream"] = json.RawMessage("false")
	request.Metadata = metadata
	return AnthropicToGeminiRequest(request)
}

func GeminiToAnthropicStreamRequest(request llm.Request) (llm.Request, error) {
	request, err := GeminiToAnthropicRequest(request)
	if err != nil {
		return llm.Request{}, err
	}
	if request.MaxOutputTokens == nil {
		return llm.Request{}, unsupported("max output tokens", "Anthropic Messages requires max_tokens for translated Gemini requests")
	}
	request.Metadata = map[string]json.RawMessage{"stream": json.RawMessage("true")}
	return request, nil
}

func AnthropicToGeminiStreamEvent(event llm.StreamEvent) error {
	if len(event.Metadata) != 0 {
		return unsupported("stream event metadata", fmt.Sprintf("event %q contains provider-specific Anthropic metadata", event.Type))
	}
	if event.Usage != nil {
		if len(event.Usage.Metadata) != 0 {
			return unsupported("usage metadata", "Anthropic usage contains provider-specific metadata")
		}
		if event.Usage.CacheWriteTokens != 0 {
			return unsupported("cache creation usage", "Gemini usage has no portable cache-write token field")
		}
	}
	switch event.Type {
	case llm.StreamEventReasoningDelta:
		return nil
	case llm.StreamEventError:
		return unsupported("stream error", "Anthropic stream errors are not mapped to Gemini stream chunks")
	case llm.StreamEventContentStart:
		switch event.Block.(type) {
		case llm.TextBlock, llm.ToolCallBlock, llm.ReasoningBlock:
		default:
			return unsupported("response content", fmt.Sprintf("stream block %T cannot be represented in Gemini output", event.Block))
		}
	case llm.StreamEventResponseStop:
		switch event.StopReason {
		case llm.StopReasonEndTurn, llm.StopReasonStopSequence, llm.StopReasonToolUse, llm.StopReasonMaxTokens, llm.StopReasonContentBlock:
		default:
			return unsupported("stop reason", "Anthropic stop reason has no Gemini finishReason mapping")
		}
	}
	return nil
}

func GeminiToAnthropicStreamEvent(event llm.StreamEvent) error {
	if len(event.Metadata) != 0 {
		return unsupported("stream event metadata", fmt.Sprintf("event %q contains provider-specific Gemini metadata", event.Type))
	}
	if event.Usage != nil {
		if len(event.Usage.Metadata) != 0 {
			return unsupported("usage metadata", "Gemini usage contains provider-specific metadata")
		}
		if event.Usage.ReasoningTokens != 0 {
			return unsupported("reasoning usage", "Anthropic Messages usage has no portable reasoning-token field")
		}
	}
	switch event.Type {
	case llm.StreamEventReasoningDelta:
		return unsupported("thinking stream", "Gemini thought parts cannot yet be represented in Anthropic Messages")
	case llm.StreamEventError:
		return unsupported("stream error", "Gemini stream errors are not mapped to Anthropic terminal events")
	case llm.StreamEventContentStart:
		switch event.Block.(type) {
		case llm.TextBlock, llm.ToolCallBlock:
		default:
			return unsupported("response content", fmt.Sprintf("stream block %T cannot be represented in Anthropic output", event.Block))
		}
	case llm.StreamEventResponseStop:
		switch event.StopReason {
		case llm.StopReasonEndTurn, llm.StopReasonStopSequence, llm.StopReasonToolUse, llm.StopReasonMaxTokens:
		case llm.StopReasonContentBlock:
			return unsupported("content block", "Gemini safety/content-block stops have no Anthropic Messages stop_reason mapping")
		default:
			return unsupported("finishReason", "Gemini finish reason has no Anthropic stop_reason mapping")
		}
	}
	return nil
}

func OpenAIToAnthropicRequest(request llm.Request) (llm.Request, error) {
	metadata := cloneMetadata(request.Metadata)
	if err := consumeStreaming(metadata); err != nil {
		return llm.Request{}, err
	}
	if raw, ok := metadata["n"]; ok {
		var n int
		if err := json.Unmarshal(raw, &n); err != nil || n != 1 {
			return llm.Request{}, unsupported("n", "Anthropic Messages supports one generated message per request")
		}
		delete(metadata, "n")
	}
	if err := rejectMetadata(metadata); err != nil {
		return llm.Request{}, err
	}
	if request.MaxOutputTokens == nil {
		return llm.Request{}, unsupported("max_tokens", "Anthropic Messages requires an explicit output-token limit")
	}
	reasoning, err := openAIReasoningToAnthropic(request.Reasoning)
	if err != nil {
		return llm.Request{}, err
	}
	request.Reasoning = reasoning
	if err := rejectNestedMetadata(request); err != nil {
		return llm.Request{}, err
	}

	request.Metadata = nil
	return request, nil
}

func AnthropicToOpenAIRequest(request llm.Request) (llm.Request, error) {
	metadata := cloneMetadata(request.Metadata)
	if err := consumeStreaming(metadata); err != nil {
		return llm.Request{}, err
	}
	if err := rejectMetadata(metadata); err != nil {
		return llm.Request{}, err
	}
	if request.Reasoning != nil {
		return llm.Request{}, unsupported("thinking", "Anthropic thinking controls cannot yet be represented losslessly in Chat Completions")
	}
	if err := rejectNestedMetadata(request); err != nil {
		return llm.Request{}, err
	}
	for _, message := range request.Messages {
		for _, block := range message.Content {
			if err := checkAnthropicBlockForOpenAI(block); err != nil {
				return llm.Request{}, err
			}
		}
	}

	request.Metadata = nil
	return request, nil
}

func OpenAIToAnthropicResponse(response llm.Response) (llm.Response, error) {
	if err := rejectMetadata(response.Metadata); err != nil {
		return llm.Response{}, err
	}
	if err := rejectMetadata(response.Usage.Metadata); err != nil {
		return llm.Response{}, err
	}
	if response.Usage.ReasoningTokens != 0 {
		return llm.Response{}, unsupported("reasoning usage", "Anthropic usage has no portable reasoning-token field")
	}
	if response.StopReason == llm.StopReasonUnknown {
		return llm.Response{}, unsupported("finish_reason", "upstream finish reason has no Anthropic stop_reason mapping")
	}
	response.Metadata = nil
	response.Usage.Metadata = nil
	return response, nil
}

func AnthropicToOpenAIResponse(response llm.Response) (llm.Response, error) {
	if err := rejectMetadata(response.Metadata); err != nil {
		return llm.Response{}, err
	}
	if err := rejectMetadata(response.Usage.Metadata); err != nil {
		return llm.Response{}, err
	}
	if response.Usage.CacheWriteTokens != 0 {
		return llm.Response{}, unsupported("cache creation usage", "Chat Completions usage has no cache-write token field")
	}
	if response.StopReason == llm.StopReasonUnknown {
		return llm.Response{}, unsupported("stop_reason", "upstream stop reason has no Chat Completions finish_reason mapping")
	}
	response.Content = stripReasoningBlocks(response.Content)
	response.Metadata = nil
	response.Usage.Metadata = nil
	return response, nil
}

func consumeStreaming(metadata map[string]json.RawMessage) error {
	raw, ok := metadata["stream"]
	if !ok {
		return nil
	}
	var stream bool
	if err := json.Unmarshal(raw, &stream); err != nil {
		return unsupported("stream", "stream must be a boolean")
	}
	if stream {
		return unsupported("stream", "cross-protocol streaming is implemented in a later slice")
	}
	delete(metadata, "stream")
	return nil
}

func rejectNestedMetadata(request llm.Request) error {
	for i, message := range request.Messages {
		if len(message.Metadata) != 0 {
			return unsupported("message metadata", fmt.Sprintf("message %d contains provider-specific metadata", i))
		}
	}
	for i, tool := range request.Tools {
		if len(tool.Metadata) != 0 {
			return unsupported("tool metadata", fmt.Sprintf("tool %d contains provider-specific metadata", i))
		}
	}
	return nil
}

func checkAnthropicBlockForOpenAI(block llm.ContentBlock) error {
	switch value := block.(type) {
	case llm.DocumentBlock:
		return unsupported("document", "Chat Completions document-block translation is not implemented")
	case llm.ReasoningBlock:
		return unsupported("thinking", "thinking blocks cannot yet be represented losslessly in Chat Completions")
	case llm.ImageBlock:
		if value.Source.Type == llm.MediaSourceFile {
			return unsupported("file image", "Chat Completions file-backed image translation is not implemented")
		}
	case llm.ToolResultBlock:
		if value.IsError {
			return unsupported("tool_result.is_error", "Chat Completions tool messages have no equivalent error flag")
		}
		for _, nested := range value.Content {
			if _, ok := nested.(llm.TextBlock); !ok {
				return unsupported("tool_result content", "Chat Completions tool-result translation currently supports text only")
			}
		}
	}
	return nil
}

func rejectMetadata(metadata map[string]json.RawMessage) error {
	if len(metadata) == 0 {
		return nil
	}
	keys := make([]string, 0, len(metadata))
	for key := range metadata {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return unsupported("provider extensions", "unsupported fields: "+strings.Join(keys, ", "))
}

func cloneMetadata(metadata map[string]json.RawMessage) map[string]json.RawMessage {
	if len(metadata) == 0 {
		return nil
	}
	clone := make(map[string]json.RawMessage, len(metadata))
	for key, value := range metadata {
		clone[key] = append(json.RawMessage(nil), value...)
	}
	return clone
}

func unsupported(feature, reason string) error {
	return llm.CompatibilityError{Feature: feature, Reason: reason}
}

func OpenAIToGeminiRequest(request llm.Request) (llm.Request, error) {
	metadata := cloneMetadata(request.Metadata)
	if err := consumeStreaming(metadata); err != nil {
		return llm.Request{}, err
	}
	if raw, ok := metadata["n"]; ok {
		var n int
		if err := json.Unmarshal(raw, &n); err != nil || n != 1 {
			return llm.Request{}, unsupported("n", "Gemini generateContent translation supports one candidate")
		}
		delete(metadata, "n")
	}
	if err := rejectMetadata(metadata); err != nil {
		return llm.Request{}, err
	}
	reasoning, err := openAIReasoningToGemini(request.Reasoning)
	if err != nil {
		return llm.Request{}, err
	}
	request.Reasoning = reasoning
	if request.ToolChoice != nil && request.ToolChoice.DisableParallel {
		return llm.Request{}, unsupported("parallel_tool_calls", "Gemini parallel-tool policy translation is not implemented")
	}
	if err := rejectNestedMetadata(request); err != nil {
		return llm.Request{}, err
	}

	seenNonSystem := false
	for i, message := range request.Messages {
		switch message.Role {
		case llm.RoleDeveloper:
			return llm.Request{}, unsupported("developer role", "Gemini generateContent has no distinct developer-message role")
		case llm.RoleSystem:
			if seenNonSystem {
				return llm.Request{}, unsupported("system message order", "Gemini systemInstruction cannot preserve interleaved system messages")
			}
			for _, block := range message.Content {
				if _, ok := block.(llm.TextBlock); !ok {
					return llm.Request{}, unsupported("system content", fmt.Sprintf("system message %d contains non-text content", i))
				}
			}
		default:
			seenNonSystem = true
		}
		for _, block := range message.Content {
			if err := checkOpenAIBlockForGemini(block); err != nil {
				return llm.Request{}, err
			}
		}
	}

	request.Metadata = nil
	return request, nil
}

func GeminiToOpenAIRequest(request llm.Request) (llm.Request, error) {
	if err := rejectMetadata(request.Metadata); err != nil {
		return llm.Request{}, err
	}
	reasoning, err := geminiReasoningToPortable(request.Reasoning)
	if err != nil {
		return llm.Request{}, err
	}
	request.Reasoning = reasoning
	if request.ToolChoice != nil && request.ToolChoice.DisableParallel {
		return llm.Request{}, unsupported("tool configuration", "Gemini parallel-tool policy cannot yet be represented in Chat Completions")
	}
	if err := rejectNestedMetadata(request); err != nil {
		return llm.Request{}, err
	}
	for _, tool := range request.Tools {
		if tool.Kind == llm.ToolKindWebSearch {
			return llm.Request{}, unsupported("web search", "target protocol cannot preserve Gemini Google Search tool semantics")
		}
	}
	for _, message := range request.Messages {
		for _, block := range message.Content {
			switch value := block.(type) {
			case llm.DocumentBlock:
				return llm.Request{}, unsupported("document", "Chat Completions cannot represent Gemini document/media parts losslessly")
			case llm.ReasoningBlock:
				return llm.Request{}, unsupported("thinking", "Gemini thought parts cannot yet be represented in Chat Completions")
			case llm.ImageBlock:
				if value.Source.Type != llm.MediaSourceBase64 {
					return llm.Request{}, unsupported("file image", "Gemini fileData images cannot be forwarded to Chat Completions losslessly")
				}
			case llm.ToolResultBlock:
				if value.IsError {
					return llm.Request{}, unsupported("function response error", "Chat Completions tool messages have no equivalent Gemini error flag")
				}
				if len(value.Content) != 1 {
					return llm.Request{}, unsupported("function response", "tool results must contain one text payload for Chat Completions")
				}
				if _, ok := value.Content[0].(llm.TextBlock); !ok {
					return llm.Request{}, unsupported("function response", "tool results must contain text for Chat Completions")
				}
			}
		}
	}
	request.Metadata = nil
	return request, nil
}

func OpenAIToGeminiResponse(response llm.Response) (llm.Response, error) {
	if err := rejectMetadata(response.Metadata); err != nil {
		return llm.Response{}, err
	}
	if err := rejectMetadata(response.Usage.Metadata); err != nil {
		return llm.Response{}, err
	}
	if response.Usage.CacheWriteTokens != 0 {
		return llm.Response{}, unsupported("cache creation usage", "Gemini usage has no portable cache-write token field")
	}
	if response.StopReason == llm.StopReasonUnknown {
		return llm.Response{}, unsupported("finish_reason", "OpenAI finish reason has no Gemini finishReason mapping")
	}
	for _, block := range response.Content {
		switch value := block.(type) {
		case llm.TextBlock:
			if len(value.Citations) != 0 {
				return llm.Response{}, unsupported("citations", "Chat Completions output cannot preserve Gemini URL citations")
			}
		case llm.DocumentBlock, llm.ImageBlock:
			return llm.Response{}, unsupported("response media", "Gemini response translation currently supports text and function calls only")
		case llm.ReasoningBlock:
			if len(value.Metadata) != 0 {
				return llm.Response{}, unsupported("reasoning metadata", "reasoning content contains provider-specific metadata")
			}
			if value.RedactedData != "" {
				return llm.Response{}, unsupported("redacted_reasoning", "opaque redacted reasoning cannot be represented as Gemini thought parts")
			}
		}
	}
	response.Metadata = nil
	response.Usage.Metadata = nil
	return response, nil
}

func GeminiToOpenAIResponse(response llm.Response) (llm.Response, error) {
	if err := rejectMetadata(response.Metadata); err != nil {
		return llm.Response{}, err
	}
	if err := rejectMetadata(response.Usage.Metadata); err != nil {
		return llm.Response{}, err
	}
	if response.Usage.CacheWriteTokens != 0 {
		return llm.Response{}, unsupported("cache creation usage", "Chat Completions has no cache-write token field")
	}
	if response.StopReason == llm.StopReasonUnknown {
		return llm.Response{}, unsupported("finishReason", "Gemini finish reason has no Chat Completions mapping")
	}
	for _, block := range response.Content {
		switch block.(type) {
		case llm.WebSearchCallBlock:
			return llm.Response{}, unsupported("web search", "Chat Completions output cannot represent Gemini web-search calls")
		case llm.DocumentBlock, llm.ImageBlock:
			return llm.Response{}, unsupported("response media", "Chat Completions cannot represent Gemini media output")
		}
	}
	response.Content = stripReasoningBlocks(response.Content)
	response.Metadata = nil
	response.Usage.Metadata = nil
	return response, nil
}

func checkOpenAIBlockForGemini(block llm.ContentBlock) error {
	switch value := block.(type) {
	case llm.ImageBlock:
		if value.Source.Type != llm.MediaSourceBase64 {
			return unsupported("image", "Gemini translation currently accepts only inline base64 images")
		}
	case llm.DocumentBlock:
		if value.Source.Type != llm.MediaSourceBase64 {
			return unsupported("document", "Gemini cross-protocol document translation requires inline base64 data")
		}
	case llm.ReasoningBlock:
		return unsupported("reasoning", "reasoning blocks cannot yet be translated to Gemini")
	case llm.ToolCallBlock:
		var object map[string]json.RawMessage
		if json.Unmarshal(value.Arguments, &object) != nil || object == nil {
			return unsupported("tool arguments", "Gemini function-call args must be a JSON object")
		}
	case llm.ToolResultBlock:
		if value.IsError {
			return unsupported("tool result error", "Gemini function response error semantics are not mapped yet")
		}
		if len(value.Content) != 1 {
			return unsupported("tool result", "Gemini function responses currently require one text block")
		}
		if _, ok := value.Content[0].(llm.TextBlock); !ok {
			return unsupported("tool result", "Gemini function responses currently require text content")
		}
	}
	return nil
}

func OpenAIToGeminiStreamRequest(request llm.Request) (llm.Request, llm.OpenAIStreamOptions, error) {
	metadata := cloneMetadata(request.Metadata)
	if err := requireStreaming(metadata); err != nil {
		return llm.Request{}, llm.OpenAIStreamOptions{}, err
	}
	options, err := consumeOpenAIStreamOptions(metadata)
	if err != nil {
		return llm.Request{}, llm.OpenAIStreamOptions{}, err
	}
	metadata["stream"] = json.RawMessage("false")
	request.Metadata = metadata
	request, err = OpenAIToGeminiRequest(request)
	if err != nil {
		return llm.Request{}, llm.OpenAIStreamOptions{}, err
	}
	return request, options, nil
}

func ResponsesToGeminiStreamRequest(request llm.Request) (llm.Request, llm.ResponsesStreamOptions, error) {
	for _, tool := range request.Tools {
		if tool.Kind == llm.ToolKindWebSearch {
			return llm.Request{}, llm.ResponsesStreamOptions{}, unsupported("web_search streaming", "Gemini grounding search calls and citations are not yet losslessly represented in translated Responses streams")
		}
	}
	metadata := cloneMetadata(request.Metadata)
	if err := requireStreaming(metadata); err != nil {
		return llm.Request{}, llm.ResponsesStreamOptions{}, err
	}
	options, err := consumeResponsesStreamOptions(metadata)
	if err != nil {
		return llm.Request{}, llm.ResponsesStreamOptions{}, err
	}
	metadata["stream"] = json.RawMessage("false")
	request.Metadata = metadata
	request, err = ResponsesToGeminiRequest(request)
	if err != nil {
		return llm.Request{}, llm.ResponsesStreamOptions{}, err
	}
	return request, options, nil
}

func GeminiToOPENAISTREAMREQUEST(request llm.Request) (llm.Request, error) {
	request, err := GeminiToOpenAIRequest(request)
	if err != nil {
		return llm.Request{}, err
	}
	request.Metadata = map[string]json.RawMessage{
		"stream":         json.RawMessage("true"),
		"stream_options": json.RawMessage(`{"include_usage":true}`),
	}
	return request, nil
}

func GeminiToOpenAIStreamEvent(event llm.StreamEvent) error {
	return validateGeminiStreamEvent(event, true, false)
}

func GeminiToResponsesStreamEvent(event llm.StreamEvent) error {
	return geminiToResponsesStreamEvent(event, false)
}

func GeminiToResponsesBufferedStreamEvent(event llm.StreamEvent) error {
	return geminiToResponsesStreamEvent(event, true)
}

func geminiToResponsesStreamEvent(event llm.StreamEvent, allowRefusal bool) error {
	if err := validateGeminiStreamEvent(event, true, true); err != nil {
		return err
	}
	if event.Type == llm.StreamEventResponseStop && event.StopReason == llm.StopReasonContentBlock && !allowRefusal {
		return unsupported("refusal", "Gemini safety/content-block stop requires stream_options.buffer_refusals=true")
	}
	return nil
}

func OpenAIToGeminiStreamEvent(event llm.StreamEvent) error {
	if len(event.Metadata) != 0 {
		return unsupported("stream event metadata", fmt.Sprintf("event %q contains provider-specific metadata", event.Type))
	}
	if event.Usage != nil {
		if len(event.Usage.Metadata) != 0 {
			return unsupported("usage metadata", "usage contains provider-specific metadata")
		}
		if event.Usage.CacheWriteTokens != 0 {
			return unsupported("cache creation usage", "Gemini usage has no portable cache-write token field")
		}
	}
	switch event.Type {
	case llm.StreamEventReasoningDelta:
		return nil
	case llm.StreamEventError:
		return unsupported("stream error", "OpenAI stream errors are not mapped to Gemini stream chunks")
	case llm.StreamEventContentStart:
		switch event.Block.(type) {
		case llm.TextBlock, llm.ToolCallBlock, llm.ReasoningBlock:
		default:
			return unsupported("response content", fmt.Sprintf("stream block %T cannot be represented in Gemini output", event.Block))
		}
	case llm.StreamEventResponseStop:
		switch event.StopReason {
		case llm.StopReasonEndTurn, llm.StopReasonStopSequence, llm.StopReasonToolUse, llm.StopReasonMaxTokens, llm.StopReasonContentBlock:
		default:
			return unsupported("finish_reason", "OpenAI finish reason has no Gemini finishReason mapping")
		}
	}
	return nil
}

func validateGeminiStreamEvent(event llm.StreamEvent, allowContentBlock, allowReasoning bool) error {
	if len(event.Metadata) != 0 {
		return unsupported("stream event metadata", fmt.Sprintf("event %q contains provider-specific Gemini metadata", event.Type))
	}
	if event.Usage != nil {
		if len(event.Usage.Metadata) != 0 {
			return unsupported("usage metadata", "Gemini usage contains provider-specific metadata")
		}
		if event.Usage.CacheWriteTokens != 0 {
			return unsupported("cache creation usage", "Gemini usage has no portable cache-write token field")
		}
	}
	switch event.Type {
	case llm.StreamEventReasoningDelta:
		if !allowReasoning {
			return unsupported("thinking stream", "Gemini thought parts cannot yet be represented losslessly")
		}
	case llm.StreamEventError:
		return unsupported("stream error", "Gemini stream errors are not translated into downstream terminal events")
	case llm.StreamEventContentStart:
		switch block := event.Block.(type) {
		case llm.TextBlock, llm.ToolCallBlock:
		case llm.ReasoningBlock:
			if !allowReasoning {
				return unsupported("thinking stream", "Gemini thought parts cannot yet be represented losslessly")
			}
			if block.Signature != "" || block.RedactedData != "" {
				return unsupported("reasoning state", "provider state cannot be represented downstream")
			}
		default:
			return unsupported("response content", fmt.Sprintf("stream block %T cannot be represented downstream", event.Block))
		}
	case llm.StreamEventResponseStop:
		switch event.StopReason {
		case llm.StopReasonEndTurn, llm.StopReasonStopSequence, llm.StopReasonToolUse, llm.StopReasonMaxTokens:
		case llm.StopReasonContentBlock:
			if !allowContentBlock {
				return unsupported("content block", "Gemini content-block stops are not supported by this downstream protocol")
			}
		default:
			return unsupported("finishReason", "Gemini finish reason has no downstream mapping")
		}
	}
	return nil
}

// OpenAIRealtimeToGeminiTextEvent validates the portable text/function/audio
// subset of OpenAI Realtime controls that can participate in Gemini Live.
func OpenAIRealtimeToGeminiTextEvent(event llm.RealtimeEvent) error {
	if len(event.Metadata) != 0 {
		return unsupported("realtime event metadata", fmt.Sprintf("event %q contains provider-specific fields", event.WireType))
	}

	switch event.Type {
	case llm.RealtimeEventSessionStart, llm.RealtimeEventSessionUpdate:
		return validateGeminiRealtimeSession(event)
	case llm.RealtimeEventItemCreate:
		if event.ToolResult != nil {
			return validateGeminiRealtimeToolResult(event.ToolResult)
		}
		return validateGeminiRealtimeMessage(event)
	case llm.RealtimeEventResponseCreate:
		if len(event.Response) != 0 {
			return unsupported("realtime response configuration", "per-response OpenAI configuration has no portable Gemini Live mapping")
		}
		return nil
	case llm.RealtimeEventInputAudioAppend:
		if event.Audio == "" {
			return unsupported("realtime audio", "audio append is empty")
		}
		if _, err := base64.StdEncoding.DecodeString(event.Audio); err != nil {
			return unsupported("realtime audio", "audio append is not valid base64")
		}
		return nil
	case llm.RealtimeEventInputAudioCommit:
		return nil
	case llm.RealtimeEventInputAudioClear:
		return unsupported("realtime audio clear", "Gemini Live has no equivalent buffer-clear control under automatic activity detection")
	case llm.RealtimeEventResponseCancel:
		return unsupported("realtime cancellation", "Gemini Live does not expose an equivalent response.cancel control")
	case llm.RealtimeEventUnknown:
		return unsupported("realtime event", fmt.Sprintf("OpenAI event %q has no Gemini Live mapping", event.WireType))
	default:
		return unsupported("realtime event", fmt.Sprintf("canonical event %q has no Gemini Live mapping", event.Type))
	}
}

func validateGeminiRealtimeSession(event llm.RealtimeEvent) error {
	if event.SessionConfig == nil {
		return unsupported("realtime session", "session control has no portable configuration")
	}
	config := event.SessionConfig
	if len(config.Metadata) != 0 {
		return unsupported("realtime session metadata", "session contains provider-specific fields")
	}
	if len(config.OutputModalities) != 1 || (config.OutputModalities[0] != "text" && config.OutputModalities[0] != "audio") {
		return unsupported("realtime modalities", "Gemini translation requires exactly one text or audio output modality")
	}
	if config.InputAudioMediaType != "" && !strings.HasPrefix(config.InputAudioMediaType, "audio/pcm;rate=") {
		return unsupported("realtime input audio format", fmt.Sprintf("%q is not raw PCM", config.InputAudioMediaType))
	}
	if config.OutputModalities[0] == "audio" && config.OutputAudioMediaType != "" && config.OutputAudioMediaType != "audio/pcm;rate=24000" {
		return unsupported("realtime output audio format", "Gemini Live output is fixed at raw PCM 24kHz")
	}
	toolNames := make(map[string]struct{}, len(config.Tools))
	for _, tool := range config.Tools {
		if tool.Name == "" || len(tool.InputSchema) == 0 || !json.Valid(tool.InputSchema) {
			return unsupported("realtime tools", "function tool must have a name and valid JSON schema")
		}
		if len(tool.Metadata) != 0 {
			return unsupported("realtime tool metadata", fmt.Sprintf("tool %q contains provider-specific fields", tool.Name))
		}
		toolNames[tool.Name] = struct{}{}
	}
	if config.ToolChoice != nil {
		if config.ToolChoice.DisableParallel {
			return unsupported("parallel tool calls", "Gemini Live has no portable disable_parallel control")
		}
		switch config.ToolChoice.Mode {
		case llm.ToolChoiceAuto, llm.ToolChoiceRequired, llm.ToolChoiceNone:
		case llm.ToolChoiceNamed:
			if _, ok := toolNames[config.ToolChoice.Name]; !ok {
				return unsupported("realtime tool choice", fmt.Sprintf("named tool %q is not declared", config.ToolChoice.Name))
			}
		default:
			return unsupported("realtime tool choice", fmt.Sprintf("mode %q has no Gemini Live mapping", config.ToolChoice.Mode))
		}
	}
	return nil
}

func validateGeminiRealtimeMessage(event llm.RealtimeEvent) error {
	if event.Message == nil {
		return unsupported("realtime item", "item is not a portable text message")
	}
	if len(event.Message.Metadata) != 0 {
		return unsupported("realtime item metadata", "item contains provider-specific fields")
	}
	switch event.Message.Role {
	case llm.RoleUser, llm.RoleAssistant:
	default:
		return unsupported("realtime role", fmt.Sprintf("role %q has no Gemini Live client-content mapping", event.Message.Role))
	}
	for _, block := range event.Message.Content {
		if _, ok := block.(llm.TextBlock); !ok {
			return unsupported("realtime content", fmt.Sprintf("content block %T is not portable to Gemini Live text", block))
		}
	}
	return nil
}

func validateGeminiRealtimeToolResult(result *llm.ToolResultBlock) error {
	if result.ToolCallID == "" {
		return unsupported("realtime tool result", "function_call_output is missing call_id")
	}
	if result.IsError {
		return unsupported("realtime tool result", "OpenAI Realtime function_call_output does not carry a portable error flag")
	}
	if len(result.Content) != 1 {
		return unsupported("realtime tool result", "Gemini Live function response requires one portable text result")
	}
	if _, ok := result.Content[0].(llm.TextBlock); !ok {
		return unsupported("realtime tool result", fmt.Sprintf("content block %T is not portable", result.Content[0]))
	}
	return nil
}

func geminiReasoningToPortable(reasoning *llm.ReasoningConfig) (*llm.ReasoningConfig, error) {
	if reasoning == nil {
		return nil, nil
	}
	if err := rejectReasoningMetadata(reasoning.Metadata); err != nil {
		return nil, err
	}
	effort := strings.ToLower(strings.TrimSpace(reasoning.Effort))
	if effort == "" && reasoning.BudgetTokens == 0 && reasoning.Summary == "" && reasoning.Mode == "" {
		return nil, unsupported("thinking", "Gemini thinking controls cannot be represented losslessly without an explicit level or budget")
	}
	if reasoning.Summary == "" {
		reasoning = cloneReasoning(reasoning)
		reasoning.Summary = "none"
	}
	if err := validatePortableSummary(reasoning.Summary); err != nil {
		return nil, err
	}
	result := cloneReasoning(reasoning)
	result.Metadata = nil

	if effort == "" {
		switch {
		case result.BudgetTokens > 0:
			switch {
			case result.BudgetTokens <= 2048:
				effort = "low"
			case result.BudgetTokens <= 16384:
				effort = "medium"
			default:
				effort = "high"
			}
		case result.Mode == "dynamic":
			effort = "medium"
		case result.Mode == "disabled" || (!result.Enabled && result.Mode == ""):
			effort = "none"
		}
	}
	result.Effort = effort
	switch effort {
	case "":
		// The only explicit control was includeThoughts/summary; chat
		// completions has no request-side summary toggle, matching 9router's
		// normalization which drops thinkingConfig in that case.
		return nil, nil
	case "none":
		result.Enabled = false
		result.Mode = "disabled"
		result.Effort = "none"
	case "auto":
		return nil, nil
	case "minimal", "low", "medium", "high", "xhigh", "max":
		result.Enabled = true
		result.Effort = effort
	default:
		return nil, unsupported("reasoning effort", "Gemini thinking level "+effort+" has no portable target mapping")
	}
	return result, nil
}

func openAIReasoningToAnthropic(reasoning *llm.ReasoningConfig) (*llm.ReasoningConfig, error) {
	if reasoning == nil {
		return nil, nil
	}
	if err := rejectReasoningMetadata(reasoning.Metadata); err != nil {
		return nil, err
	}
	result := cloneReasoning(reasoning)
	result.Metadata = nil
	if result.Summary == "" {
		result.Summary = "none"
	}
	if err := validatePortableSummary(result.Summary); err != nil {
		return nil, err
	}

	switch strings.ToLower(result.Effort) {
	case "":
	case "none":
		result.Enabled = false
		result.Mode = "disabled"
		result.Effort = ""
		result.Summary = "none"
		return result, nil
	case "minimal":
		result.Effort = "low"
	case "low", "medium", "high", "xhigh", "max":
		result.Effort = strings.ToLower(result.Effort)
	default:
		return nil, unsupported("reasoning effort", "Anthropic cannot represent OpenAI effort "+result.Effort)
	}
	result.Enabled = true
	if result.BudgetTokens > 0 {
		result.Mode = "enabled"
	} else {
		result.Mode = "adaptive"
	}
	return result, nil
}

func openAIReasoningToGemini(reasoning *llm.ReasoningConfig) (*llm.ReasoningConfig, error) {
	if reasoning == nil {
		return nil, nil
	}
	if err := rejectReasoningMetadata(reasoning.Metadata); err != nil {
		return nil, err
	}
	result := cloneReasoning(reasoning)
	result.Metadata = nil
	if result.Summary == "" {
		result.Summary = "none"
	}
	if err := validatePortableSummary(result.Summary); err != nil {
		return nil, err
	}

	switch strings.ToLower(result.Effort) {
	case "":
	case "none":
		result.Enabled = false
		result.Mode = "disabled"
		result.Effort = "none"
		result.Summary = "none"
	case "minimal", "low", "medium", "high":
		result.Enabled = true
		result.Effort = strings.ToLower(result.Effort)
	case "xhigh", "max":
		result.Enabled = true
		result.Effort = "high"
	default:
		return nil, unsupported("reasoning effort", "Gemini cannot represent OpenAI effort "+result.Effort)
	}
	return result, nil
}

func stripReasoningBlocks(content []llm.ContentBlock) []llm.ContentBlock {
	result := make([]llm.ContentBlock, 0, len(content))
	for _, block := range content {
		if _, ok := block.(llm.ReasoningBlock); ok {
			continue
		}
		result = append(result, block)
	}
	return result
}

func reasoningSummariesForResponses(content []llm.ContentBlock) ([]llm.ContentBlock, error) {
	result := make([]llm.ContentBlock, 0, len(content))
	for _, block := range content {
		reasoning, ok := block.(llm.ReasoningBlock)
		if !ok {
			result = append(result, block)
			continue
		}
		if err := rejectReasoningMetadata(reasoning.Metadata); err != nil {
			return nil, err
		}
		if reasoning.Text == "" {
			continue
		}
		result = append(result, llm.ReasoningBlock{Text: reasoning.Text})
	}
	return result, nil
}

func validatePortableSummary(summary string) error {
	switch summary {
	case "", "none", "auto", "concise", "detailed":
		return nil
	default:
		return unsupported("reasoning summary", "unsupported summary mode "+summary)
	}
}

func rejectReasoningMetadata(metadata map[string]json.RawMessage) error {
	if len(metadata) == 0 {
		return nil
	}
	keys := make([]string, 0, len(metadata))
	for key := range metadata {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return unsupported("reasoning extensions", "unsupported fields: "+strings.Join(keys, ", "))
}

func cloneReasoning(source *llm.ReasoningConfig) *llm.ReasoningConfig {
	if source == nil {
		return nil
	}
	result := *source
	if len(source.Metadata) != 0 {
		result.Metadata = make(map[string]json.RawMessage, len(source.Metadata))
		for key, value := range source.Metadata {
			result.Metadata[key] = append(json.RawMessage(nil), value...)
		}
	}
	return &result
}

func ResponsesToAnthropicRequest(request llm.Request) (llm.Request, error) {
	for _, tool := range request.Tools {
		if tool.Kind == llm.ToolKindWebSearch {
			return llm.Request{}, unsupported("web_search", "Anthropic target mapping is not implemented")
		}
	}
	metadata := cloneMetadata(request.Metadata)
	if err := consumeResponsesStatelessFlags(metadata); err != nil {
		return llm.Request{}, err
	}
	request.Metadata = metadata
	return OpenAIToAnthropicRequest(request)
}

func consumeResponsesStatelessFlags(metadata map[string]json.RawMessage) error {
	for _, key := range []string{"store", "background"} {
		raw, ok := metadata[key]
		if !ok {
			continue
		}
		var enabled bool
		if err := json.Unmarshal(raw, &enabled); err != nil {
			return unsupported(key, key+" must be a boolean")
		}
		if enabled {
			return unsupported(key, "translated Responses requests cannot preserve provider-hosted state")
		}
		delete(metadata, key)
	}
	return nil
}

func AnthropicToResponsesResponse(response llm.Response) (llm.Response, error) {
	if err := rejectMetadata(response.Metadata); err != nil {
		return llm.Response{}, err
	}
	if err := rejectMetadata(response.Usage.Metadata); err != nil {
		return llm.Response{}, err
	}
	if response.StopReason == llm.StopReasonUnknown {
		return llm.Response{}, unsupported("stop_reason", "upstream stop reason has no Responses mapping")
	}
	for _, block := range response.Content {
		switch block.(type) {
		case llm.TextBlock, llm.ToolCallBlock, llm.ReasoningBlock:
		default:
			return llm.Response{}, unsupported("response content", fmt.Sprintf("block %T cannot be represented in Responses output", block))
		}
	}
	content, err := reasoningSummariesForResponses(response.Content)
	if err != nil {
		return llm.Response{}, err
	}
	response.Content = content
	response.Metadata = nil
	response.Usage.Metadata = nil
	return response, nil
}

func ResponsesToGeminiRequest(request llm.Request) (llm.Request, error) {
	metadata := cloneMetadata(request.Metadata)
	if err := consumeResponsesStatelessFlags(metadata); err != nil {
		return llm.Request{}, err
	}
	if err := consumeStreaming(metadata); err != nil {
		return llm.Request{}, err
	}
	if err := rejectMetadata(metadata); err != nil {
		return llm.Request{}, err
	}
	reasoning, err := openAIReasoningToGemini(request.Reasoning)
	if err != nil {
		return llm.Request{}, err
	}
	request.Reasoning = reasoning
	hasWebSearch := false
	for _, tool := range request.Tools {
		if tool.Kind == llm.ToolKindWebSearch {
			hasWebSearch = true
		}
	}
	if hasWebSearch && request.ToolChoice != nil {
		if request.ToolChoice.Mode != llm.ToolChoiceAuto || request.ToolChoice.DisableParallel {
			return llm.Request{}, unsupported("tool_choice", "Gemini Google Search cannot preserve forced, disabled, named, or parallel web-search selection")
		}
		request.ToolChoice = nil
	}
	if request.ToolChoice != nil && request.ToolChoice.DisableParallel {
		return llm.Request{}, unsupported("parallel_tool_calls", "Gemini parallel-tool policy translation is not implemented")
	}
	if err := rejectNestedMetadata(request); err != nil {
		return llm.Request{}, err
	}

	normalized := make([]llm.Message, 0, len(request.Messages))
	var instructions []llm.ContentBlock
	var instructionRole llm.Role
	seenConversation := false
	for i, message := range request.Messages {
		if !seenConversation && (message.Role == llm.RoleSystem || message.Role == llm.RoleDeveloper) {
			if instructionRole != "" && instructionRole != message.Role {
				return llm.Request{}, unsupported("instruction roles", "Gemini systemInstruction cannot preserve distinct system and developer precedence")
			}
			instructionRole = message.Role
			for _, block := range message.Content {
				if _, ok := block.(llm.TextBlock); !ok {
					return llm.Request{}, unsupported("instructions", fmt.Sprintf("instruction message %d contains non-text content", i))
				}
				instructions = append(instructions, block)
			}
			continue
		}
		seenConversation = true
		if message.Role == llm.RoleSystem || message.Role == llm.RoleDeveloper {
			return llm.Request{}, unsupported("instruction order", "Gemini systemInstruction cannot preserve interleaved system or developer messages")
		}
		for _, block := range message.Content {
			if err := checkOpenAIBlockForGemini(block); err != nil {
				return llm.Request{}, err
			}
		}
		normalized = append(normalized, message)
	}
	if len(instructions) != 0 {
		normalized = append([]llm.Message{{Role: llm.RoleSystem, Content: instructions}}, normalized...)
	}

	request.Messages = normalized
	request.Metadata = nil
	return request, nil
}

func GeminiToResponsesResponse(response llm.Response) (llm.Response, error) {
	if err := rejectMetadata(response.Metadata); err != nil {
		return llm.Response{}, err
	}
	if err := rejectMetadata(response.Usage.Metadata); err != nil {
		return llm.Response{}, err
	}
	if response.Usage.CacheWriteTokens != 0 {
		return llm.Response{}, unsupported("cache creation usage", "Responses has no portable cache-write token field")
	}
	if response.StopReason == llm.StopReasonUnknown {
		return llm.Response{}, unsupported("finishReason", "Gemini finish reason has no Responses mapping")
	}
	for _, block := range response.Content {
		switch block.(type) {
		case llm.TextBlock, llm.ToolCallBlock, llm.ReasoningBlock, llm.WebSearchCallBlock:
		default:
			return llm.Response{}, unsupported("response content", fmt.Sprintf("Gemini block %T cannot be represented in Responses output", block))
		}
	}
	content, err := reasoningSummariesForResponses(response.Content)
	if err != nil {
		return llm.Response{}, err
	}
	response.Content = content
	response.Metadata = nil
	response.Usage.Metadata = nil
	return response, nil
}

func ResponsesToAnthropicStreamRequest(request llm.Request) (llm.Request, llm.ResponsesStreamOptions, error) {
	metadata := cloneMetadata(request.Metadata)
	if err := requireStreaming(metadata); err != nil {
		return llm.Request{}, llm.ResponsesStreamOptions{}, err
	}
	options, err := consumeResponsesStreamOptions(metadata)
	if err != nil {
		return llm.Request{}, llm.ResponsesStreamOptions{}, err
	}

	metadata["stream"] = json.RawMessage("false")
	request.Metadata = metadata
	request, err = ResponsesToAnthropicRequest(request)
	if err != nil {
		return llm.Request{}, llm.ResponsesStreamOptions{}, err
	}
	request.Metadata = map[string]json.RawMessage{"stream": json.RawMessage("true")}
	return request, options, nil
}

func AnthropicToResponsesStreamEvent(event llm.StreamEvent) error {
	return anthropicToResponsesStreamEvent(event, false)
}

func AnthropicToResponsesBufferedStreamEvent(event llm.StreamEvent) error {
	return anthropicToResponsesStreamEvent(event, true)
}

func anthropicToResponsesStreamEvent(event llm.StreamEvent, allowRefusal bool) error {
	if len(event.Metadata) != 0 {
		return unsupported("stream event metadata", fmt.Sprintf("event %q contains provider-specific metadata", event.Type))
	}
	if event.Type == llm.StreamEventError && event.Error == nil {
		return unsupported("stream error", "provider stream error is missing a portable error payload")
	}
	if event.Usage != nil && len(event.Usage.Metadata) != 0 {
		return unsupported("usage metadata", "usage contains provider-specific metadata")
	}
	if event.Type == llm.StreamEventContentStart {
		switch block := event.Block.(type) {
		case llm.TextBlock, llm.ToolCallBlock:
		case llm.ReasoningBlock:
			if block.Signature != "" || block.RedactedData != "" {
				return unsupported("reasoning state", "provider state cannot be represented by Responses")
			}
		default:
			return unsupported("response content", fmt.Sprintf("stream block %T cannot be represented in Responses output", event.Block))
		}
	}
	if event.Type == llm.StreamEventResponseStop {
		switch event.StopReason {
		case llm.StopReasonEndTurn, llm.StopReasonStopSequence, llm.StopReasonToolUse, llm.StopReasonMaxTokens:
		case llm.StopReasonContentBlock:
			if !allowRefusal {
				return unsupported("refusal", "Anthropic refusal/content-block stop requires stream_options.buffer_refusals=true")
			}
		default:
			return unsupported("stop_reason", "upstream stop reason has no Responses terminal-event mapping")
		}
	}
	return nil
}

func consumeResponsesStreamOptions(metadata map[string]json.RawMessage) (llm.ResponsesStreamOptions, error) {
	options := llm.ResponsesStreamOptions{IncludeObfuscation: true}
	raw, ok := metadata["stream_options"]
	if !ok {
		return options, nil
	}
	delete(metadata, "stream_options")

	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return llm.ResponsesStreamOptions{}, unsupported("stream_options", "must be an object")
	}
	for key, value := range object {
		switch key {
		case "include_obfuscation":
			if err := json.Unmarshal(value, &options.IncludeObfuscation); err != nil {
				return llm.ResponsesStreamOptions{}, unsupported("stream_options.include_obfuscation", "must be a boolean")
			}
		case "buffer_refusals":
			if err := json.Unmarshal(value, &options.BufferRefusals); err != nil {
				return llm.ResponsesStreamOptions{}, unsupported("stream_options.buffer_refusals", "must be a boolean")
			}
		default:
			return llm.ResponsesStreamOptions{}, unsupported("stream_options", fmt.Sprintf("unsupported field %q", key))
		}
	}
	return options, nil
}

func OpenAIToAnthropicStreamRequest(request llm.Request) (llm.Request, llm.OpenAIStreamOptions, error) {
	metadata := cloneMetadata(request.Metadata)
	if err := requireStreaming(metadata); err != nil {
		return llm.Request{}, llm.OpenAIStreamOptions{}, err
	}
	options, err := consumeOpenAIStreamOptions(metadata)
	if err != nil {
		return llm.Request{}, llm.OpenAIStreamOptions{}, err
	}

	// Reuse the non-stream compatibility checks after consuming stream-only
	// controls. The resulting Anthropic wire request explicitly re-enables
	// streaming below.
	encodedFalse, _ := json.Marshal(false)
	metadata["stream"] = encodedFalse
	request.Metadata = metadata
	request, err = OpenAIToAnthropicRequest(request)
	if err != nil {
		return llm.Request{}, llm.OpenAIStreamOptions{}, err
	}
	request.Metadata = map[string]json.RawMessage{"stream": json.RawMessage("true")}
	return request, options, nil
}

func AnthropicToOPENAISTREAMREQUEST(request llm.Request) (llm.Request, error) {
	metadata := cloneMetadata(request.Metadata)
	if err := requireStreaming(metadata); err != nil {
		return llm.Request{}, err
	}
	delete(metadata, "stream")
	request.Metadata = metadata

	request, err := AnthropicToOpenAIRequest(request)
	if err != nil {
		return llm.Request{}, err
	}
	request.Metadata = map[string]json.RawMessage{
		"stream":         json.RawMessage("true"),
		"stream_options": json.RawMessage(`{"include_usage":true}`),
	}
	return request, nil
}

func requireStreaming(metadata map[string]json.RawMessage) error {
	raw, ok := metadata["stream"]
	if !ok {
		return unsupported("stream", "streaming translation requires stream: true")
	}
	var stream bool
	if err := json.Unmarshal(raw, &stream); err != nil {
		return unsupported("stream", "stream must be a boolean")
	}
	if !stream {
		return unsupported("stream", "streaming translation requires stream: true")
	}
	return nil
}

func consumeOpenAIStreamOptions(metadata map[string]json.RawMessage) (llm.OpenAIStreamOptions, error) {
	raw, ok := metadata["stream_options"]
	if !ok {
		return llm.OpenAIStreamOptions{}, nil
	}
	delete(metadata, "stream_options")

	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return llm.OpenAIStreamOptions{}, unsupported("stream_options", "must be an object")
	}
	var options llm.OpenAIStreamOptions
	for key, value := range object {
		switch key {
		case "include_usage":
			if err := json.Unmarshal(value, &options.IncludeUsage); err != nil {
				return llm.OpenAIStreamOptions{}, unsupported("stream_options.include_usage", "must be a boolean")
			}
		default:
			return llm.OpenAIStreamOptions{}, unsupported("stream_options", fmt.Sprintf("unsupported field %q", key))
		}
	}
	return options, nil
}

func OpenAIToAnthropicStreamEvent(event llm.StreamEvent) error {
	if len(event.Metadata) != 0 {
		return unsupported("stream event metadata", fmt.Sprintf("event %q contains provider-specific metadata", event.Type))
	}
	if event.Type == llm.StreamEventReasoningDelta {
		return unsupported("reasoning stream", "Anthropic reasoning translation is not implemented")
	}
	if event.Usage != nil {
		if len(event.Usage.Metadata) != 0 {
			return unsupported("usage metadata", "usage contains provider-specific metadata")
		}
		if event.Usage.ReasoningTokens != 0 {
			return unsupported("reasoning usage", "Anthropic usage has no portable reasoning-token field")
		}
	}
	return nil
}

func AnthropicToOpenAIStreamEvent(event llm.StreamEvent) error {
	if len(event.Metadata) != 0 {
		return unsupported("stream event metadata", fmt.Sprintf("event %q contains provider-specific metadata", event.Type))
	}
	if event.Type == llm.StreamEventReasoningDelta {
		return unsupported("thinking stream", "Chat Completions reasoning translation is not implemented")
	}
	if event.Usage != nil {
		if len(event.Usage.Metadata) != 0 {
			return unsupported("usage metadata", "usage contains provider-specific metadata")
		}
		if event.Usage.CacheWriteTokens != 0 {
			return unsupported("cache creation usage", "Chat Completions usage has no cache-write token field")
		}
	}
	return nil
}
