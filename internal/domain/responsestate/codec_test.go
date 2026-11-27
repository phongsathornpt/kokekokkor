package responsestate_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/responsestate"
)

// TestMarshalMessagesRoundTripsEveryBlock guards the invariant that persisted
// conversation history is lossless: a stored response's assistant output may
// carry reasoning, search-call or audio blocks, and dropping any of them would
// silently change what a later request replays to the upstream.
func TestMarshalMessagesRoundTripsEveryBlock(t *testing.T) {
	original := []llm.Message{
		{
			Role: llm.RoleUser,
			Name: "requester",
			Content: []llm.ContentBlock{
				llm.TextBlock{
					Text:      "hello",
					Citations: []llm.URLCitation{{StartIndex: 0, EndIndex: 5, URL: "https://example.com", Title: "Example"}},
				},
				llm.ImageBlock{
					Source:  llm.MediaSource{Type: llm.MediaSourceURL, URL: "https://example.com/a.png", MediaType: "image/png"},
					AltText: "a picture",
				},
				llm.DocumentBlock{
					Source:  llm.MediaSource{Type: llm.MediaSourceBase64, Data: "aGVsbG8=", MediaType: "application/pdf"},
					Name:    "doc.pdf",
					Context: "quarterly report",
				},
			},
		},
		{
			Role: llm.RoleAssistant,
			Content: []llm.ContentBlock{
				llm.ReasoningBlock{
					Text:         "thinking",
					Signature:    "sig-1",
					RedactedData: "redacted-1",
					Metadata:     map[string]json.RawMessage{"provider": json.RawMessage(`{"a":1}`)},
				},
				llm.WebSearchCallBlock{Queries: []string{"go generics", "atomic pointer"}},
				llm.AudioBlock{MediaType: "audio/mpeg"},
				llm.ToolCallBlock{ID: "call-1", Name: "lookup", Arguments: json.RawMessage(`{"q":"x"}`)},
				llm.ToolResultBlock{
					ToolCallID: "call-1",
					Name:       "lookup",
					IsError:    true,
					Content: []llm.ContentBlock{
						llm.TextBlock{Text: "nested text"},
						llm.ToolResultBlock{
							ToolCallID: "call-2",
							Content:    []llm.ContentBlock{llm.TextBlock{Text: "deeper"}},
						},
					},
				},
			},
		},
	}

	encoded, err := responsestate.MarshalMessages(original)
	if err != nil {
		t.Fatalf("MarshalMessages returned error: %v", err)
	}
	decoded, err := responsestate.UnmarshalMessages(encoded)
	if err != nil {
		t.Fatalf("UnmarshalMessages returned error: %v", err)
	}

	if len(decoded) != len(original) {
		t.Fatalf("message count = %d, want %d", len(decoded), len(original))
	}
	for i := range original {
		if decoded[i].Role != original[i].Role || decoded[i].Name != original[i].Name {
			t.Errorf("message %d header = (%q,%q), want (%q,%q)", i, decoded[i].Role, decoded[i].Name, original[i].Role, original[i].Name)
		}
		if len(decoded[i].Content) != len(original[i].Content) {
			t.Fatalf("message %d block count = %d, want %d", i, len(decoded[i].Content), len(original[i].Content))
		}
		for j := range original[i].Content {
			roundTrip(t, i, j, original[i].Content[j], decoded[i].Content[j])
		}
	}
}

func roundTrip(t *testing.T, messageIndex, blockIndex int, want, got llm.ContentBlock) {
	t.Helper()
	switch expected := want.(type) {
	case llm.TextBlock:
		actual, ok := got.(llm.TextBlock)
		if !ok {
			t.Fatalf("message %d block %d = %T, want llm.TextBlock", messageIndex, blockIndex, got)
		}
		if actual.Text != expected.Text || len(actual.Citations) != len(expected.Citations) {
			t.Fatalf("text block = %#v, want %#v", actual, expected)
		}
		for k := range expected.Citations {
			if actual.Citations[k] != expected.Citations[k] {
				t.Fatalf("citation %d = %#v, want %#v", k, actual.Citations[k], expected.Citations[k])
			}
		}
	case llm.ImageBlock:
		actual, ok := got.(llm.ImageBlock)
		if !ok {
			t.Fatalf("message %d block %d = %T, want llm.ImageBlock", messageIndex, blockIndex, got)
		}
		if actual != expected {
			t.Fatalf("image block = %#v, want %#v", actual, expected)
		}
	case llm.DocumentBlock:
		actual, ok := got.(llm.DocumentBlock)
		if !ok {
			t.Fatalf("message %d block %d = %T, want llm.DocumentBlock", messageIndex, blockIndex, got)
		}
		if actual != expected {
			t.Fatalf("document block = %#v, want %#v", actual, expected)
		}
	case llm.ReasoningBlock:
		actual, ok := got.(llm.ReasoningBlock)
		if !ok {
			t.Fatalf("message %d block %d = %T, want llm.ReasoningBlock", messageIndex, blockIndex, got)
		}
		if actual.Text != expected.Text || actual.Signature != expected.Signature || actual.RedactedData != expected.RedactedData {
			t.Fatalf("reasoning block = %#v, want %#v", actual, expected)
		}
		if len(actual.Metadata) != len(expected.Metadata) {
			t.Fatalf("reasoning metadata = %#v, want %#v", actual.Metadata, expected.Metadata)
		}
		for key, value := range expected.Metadata {
			if string(actual.Metadata[key]) != string(value) {
				t.Fatalf("reasoning metadata[%q] = %s, want %s", key, actual.Metadata[key], value)
			}
		}
	case llm.WebSearchCallBlock:
		actual, ok := got.(llm.WebSearchCallBlock)
		if !ok {
			t.Fatalf("message %d block %d = %T, want llm.WebSearchCallBlock", messageIndex, blockIndex, got)
		}
		if strings.Join(actual.Queries, "|") != strings.Join(expected.Queries, "|") {
			t.Fatalf("web search queries = %v, want %v", actual.Queries, expected.Queries)
		}
	case llm.AudioBlock:
		actual, ok := got.(llm.AudioBlock)
		if !ok {
			t.Fatalf("message %d block %d = %T, want llm.AudioBlock", messageIndex, blockIndex, got)
		}
		if actual != expected {
			t.Fatalf("audio block = %#v, want %#v", actual, expected)
		}
	case llm.ToolCallBlock:
		actual, ok := got.(llm.ToolCallBlock)
		if !ok {
			t.Fatalf("message %d block %d = %T, want llm.ToolCallBlock", messageIndex, blockIndex, got)
		}
		if actual.ID != expected.ID || actual.Name != expected.Name || string(actual.Arguments) != string(expected.Arguments) {
			t.Fatalf("tool call block = %#v, want %#v", actual, expected)
		}
	case llm.ToolResultBlock:
		actual, ok := got.(llm.ToolResultBlock)
		if !ok {
			t.Fatalf("message %d block %d = %T, want llm.ToolResultBlock", messageIndex, blockIndex, got)
		}
		if actual.ToolCallID != expected.ToolCallID || actual.Name != expected.Name || actual.IsError != expected.IsError {
			t.Fatalf("tool result block = %#v, want %#v", actual, expected)
		}
		if len(actual.Content) != len(expected.Content) {
			t.Fatalf("tool result %d nested block count = %d, want %d", blockIndex, len(actual.Content), len(expected.Content))
		}
		for k := range expected.Content {
			roundTrip(t, messageIndex, blockIndex, expected.Content[k], actual.Content[k])
		}
	default:
		t.Fatalf("message %d block %d has unhandled type %T", messageIndex, blockIndex, want)
	}
}

// TestMarshalMessagesRejectsNestedToolResults enforces the depth bound so a
// corrupt or hostile persisted payload cannot drive unbounded recursion.
func TestMarshalMessagesRejectsNestedToolResults(t *testing.T) {
	var block llm.ContentBlock = llm.TextBlock{Text: "leaf"}
	for i := 0; i < 32; i++ {
		block = llm.ToolResultBlock{ToolCallID: "call", Content: []llm.ContentBlock{block}}
	}
	if _, err := responsestate.MarshalMessages([]llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{block}}}); err == nil {
		t.Fatal("MarshalMessages accepted deeply nested tool results, want error")
	}
}

func TestUnmarshalMessagesRejectsDeeplyNestedToolResults(t *testing.T) {
	payload := `[{"role":"user","content":[{"type":"tool_result","tool_call_id":"call","content":[` +
		strings.Repeat(`{"type":"tool_result","tool_call_id":"call","content":[`, 32) +
		`{"type":"text","text":"leaf"}` +
		strings.Repeat(`]}`, 32) +
		`]}]}]`
	if _, err := responsestate.UnmarshalMessages([]byte(payload)); err == nil {
		t.Fatal("UnmarshalMessages accepted deeply nested tool results, want error")
	}
}

// TestMarshalMessagesRejectsMessageMetadata documents that message-level
// metadata is not portable across protocols and is refused rather than dropped.
func TestMarshalMessagesRejectsMessageMetadata(t *testing.T) {
	message := llm.Message{
		Role:     llm.RoleUser,
		Content:  []llm.ContentBlock{llm.TextBlock{Text: "hi"}},
		Metadata: map[string]json.RawMessage{"trace": json.RawMessage(`"x"`)},
	}
	if _, err := responsestate.MarshalMessages([]llm.Message{message}); err == nil {
		t.Fatal("MarshalMessages accepted message metadata, want error")
	}
}

func TestUnmarshalMessagesRejectsUnknownBlockType(t *testing.T) {
	payload := `[{"role":"user","content":[{"type":"telepathy","text":"hi"}]}]`
	if _, err := responsestate.UnmarshalMessages([]byte(payload)); err == nil {
		t.Fatal("UnmarshalMessages accepted an unknown block type, want error")
	}
}

func TestUnmarshalMessagesRejectsImageWithoutSource(t *testing.T) {
	payload := `[{"role":"user","content":[{"type":"image"}]}]`
	if _, err := responsestate.UnmarshalMessages([]byte(payload)); err == nil {
		t.Fatal("UnmarshalMessages accepted an image block without a source, want error")
	}
}
