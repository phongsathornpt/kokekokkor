package anthropic

import (
	"encoding/json"
	"fmt"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/protocol/internal/wireutil"
)

type messagesResponse struct {
	ID           string          `json:"id"`
	Type         string          `json:"type"`
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	Model        string          `json:"model"`
	StopReason   string          `json:"stop_reason"`
	StopSequence *string         `json:"stop_sequence"`
	Usage        messagesUsage   `json:"usage"`
}

type messagesUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens,omitempty"`
}

func DecodeMessagesResponse(data []byte) (llm.Response, error) {
	var wire messagesResponse
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Response{}, fmt.Errorf("decode Anthropic Messages response: %w", err)
	}
	if wire.Role != "" && wire.Role != "assistant" {
		return llm.Response{}, fmt.Errorf("unexpected Anthropic response role %q", wire.Role)
	}
	content, err := decodeAnthropicContent(wire.Content)
	if err != nil {
		return llm.Response{}, fmt.Errorf("decode Anthropic response content: %w", err)
	}

	metadata, err := wireutil.TopLevelMetadata(data, "id", "type", "role", "content", "model", "stop_reason", "stop_sequence", "usage")
	if err != nil {
		return llm.Response{}, fmt.Errorf("decode Anthropic response metadata: %w", err)
	}
	if metadata == nil {
		metadata = make(map[string]json.RawMessage)
	}

	response := llm.Response{
		ID:         wire.ID,
		Model:      wire.Model,
		Content:    content,
		StopReason: decodeAnthropicStopReason(wire.StopReason),
		Usage: llm.Usage{
			InputTokens:      wire.Usage.InputTokens,
			OutputTokens:     wire.Usage.OutputTokens,
			CacheReadTokens:  wire.Usage.CacheReadInputTokens,
			CacheWriteTokens: wire.Usage.CacheCreationInputTokens,
		},
		Metadata: metadata,
	}
	if wire.StopSequence != nil {
		response.StopSequence = *wire.StopSequence
	}
	return response, nil
}

func EncodeMessagesResponse(response llm.Response) ([]byte, error) {
	content, err := encodeAnthropicContent(response.Content)
	if err != nil {
		return nil, fmt.Errorf("encode Anthropic response content: %w", err)
	}
	stopReason, err := encodeAnthropicStopReason(response.StopReason)
	if err != nil {
		return nil, err
	}
	var stopSequence *string
	if response.StopSequence != "" {
		value := response.StopSequence
		stopSequence = &value
	}

	wire := messagesResponse{
		ID:           response.ID,
		Type:         "message",
		Role:         "assistant",
		Content:      content,
		Model:        response.Model,
		StopReason:   stopReason,
		StopSequence: stopSequence,
		Usage: messagesUsage{
			InputTokens:              response.Usage.InputTokens,
			OutputTokens:             response.Usage.OutputTokens,
			CacheReadInputTokens:     response.Usage.CacheReadTokens,
			CacheCreationInputTokens: response.Usage.CacheWriteTokens,
		},
	}
	known, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode Anthropic Messages response: %w", err)
	}
	return wireutil.MergeMetadata(known, response.Metadata)
}

var anthropicStopReasons = map[string]llm.StopReason{
	"end_turn":      llm.StopReasonEndTurn,
	"max_tokens":    llm.StopReasonMaxTokens,
	"stop_sequence": llm.StopReasonStopSequence,
	"tool_use":      llm.StopReasonToolUse,
	"refusal":       llm.StopReasonContentBlock,
}

var anthropicStopReasonValues = map[llm.StopReason]string{
	llm.StopReasonEndTurn:      "end_turn",
	llm.StopReasonMaxTokens:    "max_tokens",
	llm.StopReasonStopSequence: "stop_sequence",
	llm.StopReasonToolUse:      "tool_use",
	llm.StopReasonContentBlock: "refusal",
}

func decodeAnthropicStopReason(reason string) llm.StopReason {
	return wireutil.DecodeStopReason(reason, anthropicStopReasons)
}

func encodeAnthropicStopReason(reason llm.StopReason) (string, error) {
	return wireutil.EncodeStopReason(reason, "for Anthropic response", anthropicStopReasonValues)
}
