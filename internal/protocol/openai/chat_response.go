package openai

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/protocol/internal/wireutil"
)

type chatCompletionResponse struct {
	ID      string                 `json:"id"`
	Object  string                 `json:"object"`
	Created int64                  `json:"created"`
	Model   string                 `json:"model"`
	Choices []chatCompletionChoice `json:"choices"`
	Usage   *chatCompletionUsage   `json:"usage,omitempty"`
}

type chatCompletionChoice struct {
	Index        int         `json:"index"`
	Message      chatMessage `json:"message"`
	FinishReason string      `json:"finish_reason"`
}

type chatCompletionUsage struct {
	PromptTokens            int64                   `json:"prompt_tokens"`
	CompletionTokens        int64                   `json:"completion_tokens"`
	TotalTokens             int64                   `json:"total_tokens"`
	PromptTokensDetails     *promptTokenDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *completionTokenDetails `json:"completion_tokens_details,omitempty"`
}

type promptTokenDetails struct {
	CachedTokens int64 `json:"cached_tokens,omitempty"`
}

type completionTokenDetails struct {
	ReasoningTokens int64 `json:"reasoning_tokens,omitempty"`
}

func DecodeChatResponse(data []byte) (llm.Response, error) {
	var wire chatCompletionResponse
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Response{}, fmt.Errorf("decode OpenAI chat response: %w", err)
	}
	if len(wire.Choices) != 1 {
		return llm.Response{}, fmt.Errorf("OpenAI chat response has %d choices; cross-protocol translation requires exactly one", len(wire.Choices))
	}

	messages, err := decodeChatMessage(wire.Choices[0].Message)
	if err != nil {
		return llm.Response{}, fmt.Errorf("decode OpenAI assistant message: %w", err)
	}
	if len(messages) != 1 || messages[0].Role != llm.RoleAssistant {
		return llm.Response{}, fmt.Errorf("OpenAI chat response did not contain one assistant message")
	}

	response := llm.Response{
		ID:         wire.ID,
		Model:      wire.Model,
		Content:    messages[0].Content,
		StopReason: decodeChatFinishReason(wire.Choices[0].FinishReason),
	}
	if wire.Usage != nil {
		response.Usage = usageFromCompletion(wire.Usage)
	}
	return response, nil
}

func EncodeChatResponse(response llm.Response) ([]byte, error) {
	messages, err := encodeChatMessage(llm.Message{Role: llm.RoleAssistant, Content: response.Content})
	if err != nil {
		return nil, fmt.Errorf("encode OpenAI assistant message: %w", err)
	}
	if len(messages) != 1 || messages[0].Role != "assistant" {
		return nil, fmt.Errorf("canonical response cannot be represented as one OpenAI assistant message")
	}
	finishReason, err := encodeChatFinishReason(response.StopReason)
	if err != nil {
		return nil, err
	}

	usage := completionUsage(response.Usage)

	wire := chatCompletionResponse{
		ID:      response.ID,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   response.Model,
		Choices: []chatCompletionChoice{{
			Index:        0,
			Message:      messages[0],
			FinishReason: finishReason,
		}},
		Usage: usage,
	}
	known, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode OpenAI chat response: %w", err)
	}
	return wireutil.MergeMetadata(known, response.Metadata)
}

var chatFinishReasons = map[string]llm.StopReason{
	"stop":           llm.StopReasonEndTurn,
	"length":         llm.StopReasonMaxTokens,
	"tool_calls":     llm.StopReasonToolUse,
	"function_call":  llm.StopReasonToolUse,
	"content_filter": llm.StopReasonContentBlock,
}

var chatFinishReasonValues = map[llm.StopReason]string{
	llm.StopReasonEndTurn:      "stop",
	llm.StopReasonStopSequence: "stop",
	llm.StopReasonMaxTokens:    "length",
	llm.StopReasonToolUse:      "tool_calls",
	llm.StopReasonContentBlock: "content_filter",
}

func decodeChatFinishReason(reason string) llm.StopReason {
	return wireutil.DecodeStopReason(reason, chatFinishReasons)
}

func encodeChatFinishReason(reason llm.StopReason) (string, error) {
	return wireutil.EncodeStopReason(reason, "for OpenAI chat response", chatFinishReasonValues)
}

func usageFromCompletion(usage *chatCompletionUsage) llm.Usage {
	result := llm.Usage{
		InputTokens:  usage.PromptTokens,
		OutputTokens: usage.CompletionTokens,
	}
	if usage.PromptTokensDetails != nil {
		result.CacheReadTokens = usage.PromptTokensDetails.CachedTokens
	}
	if usage.CompletionTokensDetails != nil {
		result.ReasoningTokens = usage.CompletionTokensDetails.ReasoningTokens
	}
	return result
}

func completionUsage(usage llm.Usage) *chatCompletionUsage {
	wire := &chatCompletionUsage{
		PromptTokens:     usage.InputTokens,
		CompletionTokens: usage.OutputTokens,
		TotalTokens:      usage.InputTokens + usage.OutputTokens,
	}
	if usage.CacheReadTokens != 0 {
		wire.PromptTokensDetails = &promptTokenDetails{CachedTokens: usage.CacheReadTokens}
	}
	if usage.ReasoningTokens != 0 {
		wire.CompletionTokensDetails = &completionTokenDetails{ReasoningTokens: usage.ReasoningTokens}
	}
	return wire
}
