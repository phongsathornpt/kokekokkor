package responsestate

import (
	"encoding/json"
	"fmt"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
)

// maxBlockDepth bounds how deep ToolResultBlock content may nest. The domain
// model allows a tool result to carry content blocks, which could in principle
// carry another tool result; without a limit a hostile or corrupt payload could
// drive unbounded recursion while encoding or decoding persisted state.
const maxBlockDepth = 8

type messageWire struct {
	Role    llm.Role    `json:"role"`
	Name    string      `json:"name,omitempty"`
	Content []blockWire `json:"content"`
}

type blockWire struct {
	Type string `json:"type"`
	// text + citations
	Text      string            `json:"text,omitempty"`
	Citations []llm.URLCitation `json:"citations,omitempty"`
	// image + document
	Source  *llm.MediaSource `json:"source,omitempty"`
	AltText string           `json:"alt_text,omitempty"`
	Name    string           `json:"name,omitempty"`
	Context string           `json:"context,omitempty"`
	// tool_call
	ID        string          `json:"id,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	// tool_result
	ToolCallID string      `json:"tool_call_id,omitempty"`
	Content    []blockWire `json:"content,omitempty"`
	IsError    bool        `json:"is_error,omitempty"`
	// reasoning
	Signature    string                     `json:"signature,omitempty"`
	RedactedData string                     `json:"redacted_data,omitempty"`
	Metadata     map[string]json.RawMessage `json:"metadata,omitempty"`
	// web_search_call
	Queries []string `json:"queries,omitempty"`
	// audio
	MediaType string `json:"media_type,omitempty"`
}

func MarshalMessages(messages []llm.Message) ([]byte, error) {
	wire := make([]messageWire, 0, len(messages))
	for i, message := range messages {
		if len(message.Metadata) != 0 {
			return nil, fmt.Errorf("message %d contains nonportable metadata", i)
		}
		item := messageWire{Role: message.Role, Name: message.Name}
		for j, block := range message.Content {
			encoded, err := marshalBlock(block, 0)
			if err != nil {
				return nil, fmt.Errorf("message %d block %d: %w", i, j, err)
			}
			item.Content = append(item.Content, encoded)
		}
		wire = append(wire, item)
	}
	return json.Marshal(wire)
}

func UnmarshalMessages(data []byte) ([]llm.Message, error) {
	var wire []messageWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, fmt.Errorf("decode response state messages: %w", err)
	}
	messages := make([]llm.Message, 0, len(wire))
	for i, item := range wire {
		message := llm.Message{Role: item.Role, Name: item.Name}
		for j, block := range item.Content {
			decoded, err := unmarshalBlock(block, 0)
			if err != nil {
				return nil, fmt.Errorf("message %d block %d: %w", i, j, err)
			}
			message.Content = append(message.Content, decoded)
		}
		messages = append(messages, message)
	}
	return messages, nil
}

// marshalBlock encodes one canonical content block. Every block the canonical
// model can produce is persistable: history retained for a stored response or a
// conversation carries whatever the upstream returned, including reasoning and
// search-call blocks, so refusing them would fail the whole state write.
func marshalBlock(block llm.ContentBlock, depth int) (blockWire, error) {
	if depth > maxBlockDepth {
		return blockWire{}, fmt.Errorf("content block nesting exceeds %d levels", maxBlockDepth)
	}
	switch value := block.(type) {
	case llm.TextBlock:
		return blockWire{Type: "text", Text: value.Text, Citations: append([]llm.URLCitation(nil), value.Citations...)}, nil
	case llm.ImageBlock:
		source := value.Source
		return blockWire{Type: "image", Source: &source, AltText: value.AltText}, nil
	case llm.DocumentBlock:
		source := value.Source
		return blockWire{Type: "document", Source: &source, Name: value.Name, Context: value.Context}, nil
	case llm.ToolCallBlock:
		return blockWire{Type: "tool_call", ID: value.ID, Name: value.Name, Arguments: append(json.RawMessage(nil), value.Arguments...)}, nil
	case llm.ToolResultBlock:
		wire := blockWire{Type: "tool_result", ToolCallID: value.ToolCallID, Name: value.Name, IsError: value.IsError}
		for _, nested := range value.Content {
			encoded, err := marshalBlock(nested, depth+1)
			if err != nil {
				return blockWire{}, err
			}
			wire.Content = append(wire.Content, encoded)
		}
		return wire, nil
	case llm.ReasoningBlock:
		return blockWire{
			Type:         "reasoning",
			Text:         value.Text,
			Signature:    value.Signature,
			RedactedData: value.RedactedData,
			Metadata:     cloneRawMessages(value.Metadata),
		}, nil
	case llm.WebSearchCallBlock:
		return blockWire{Type: "web_search_call", Queries: append([]string(nil), value.Queries...)}, nil
	case llm.AudioBlock:
		return blockWire{Type: "audio", MediaType: value.MediaType}, nil
	default:
		return blockWire{}, fmt.Errorf("content block %T is not persistable response state", block)
	}
}

func unmarshalBlock(wire blockWire, depth int) (llm.ContentBlock, error) {
	if depth > maxBlockDepth {
		return nil, fmt.Errorf("content block nesting exceeds %d levels", maxBlockDepth)
	}
	switch wire.Type {
	case "text":
		return llm.TextBlock{Text: wire.Text, Citations: append([]llm.URLCitation(nil), wire.Citations...)}, nil
	case "image":
		if wire.Source == nil {
			return nil, fmt.Errorf("image state is missing source")
		}
		return llm.ImageBlock{Source: *wire.Source, AltText: wire.AltText}, nil
	case "document":
		if wire.Source == nil {
			return nil, fmt.Errorf("document state is missing source")
		}
		return llm.DocumentBlock{Source: *wire.Source, Name: wire.Name, Context: wire.Context}, nil
	case "tool_call":
		return llm.ToolCallBlock{ID: wire.ID, Name: wire.Name, Arguments: append(json.RawMessage(nil), wire.Arguments...)}, nil
	case "tool_result":
		result := llm.ToolResultBlock{ToolCallID: wire.ToolCallID, Name: wire.Name, IsError: wire.IsError}
		for _, nested := range wire.Content {
			decoded, err := unmarshalBlock(nested, depth+1)
			if err != nil {
				return nil, err
			}
			result.Content = append(result.Content, decoded)
		}
		return result, nil
	case "reasoning":
		return llm.ReasoningBlock{
			Text:         wire.Text,
			Signature:    wire.Signature,
			RedactedData: wire.RedactedData,
			Metadata:     cloneRawMessages(wire.Metadata),
		}, nil
	case "web_search_call":
		return llm.WebSearchCallBlock{Queries: append([]string(nil), wire.Queries...)}, nil
	case "audio":
		return llm.AudioBlock{MediaType: wire.MediaType}, nil
	default:
		return nil, fmt.Errorf("unsupported response state block %q", wire.Type)
	}
}

func cloneRawMessages(source map[string]json.RawMessage) map[string]json.RawMessage {
	if len(source) == 0 {
		return nil
	}
	cloned := make(map[string]json.RawMessage, len(source))
	for key, value := range source {
		cloned[key] = append(json.RawMessage(nil), value...)
	}
	return cloned
}
