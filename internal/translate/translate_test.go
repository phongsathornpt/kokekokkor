package translate

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
)

// translationDirection couples a source->target protocol pair with the pure
// request/response mapping functions the runtime dispatches to.
type translationDirection struct {
	name        string
	source      string
	target      string
	request     func(llm.Request) (llm.Request, error)
	response    func(llm.Response) (llm.Response, error)
	needsTokens bool
}

func translationDirections() []translationDirection {
	return []translationDirection{
		{
			name:        "openai_to_anthropic",
			source:      "openai",
			target:      "anthropic",
			request:     OpenAIToAnthropicRequest,
			response:    OpenAIToAnthropicResponse,
			needsTokens: true,
		},
		{
			name:     "anthropic_to_openai",
			source:   "anthropic",
			target:   "openai",
			request:  AnthropicToOpenAIRequest,
			response: AnthropicToOpenAIResponse,
		},
		{
			name:     "openai_to_gemini",
			source:   "openai",
			target:   "gemini",
			request:  OpenAIToGeminiRequest,
			response: OpenAIToGeminiResponse,
		},
		{
			name:     "gemini_to_openai",
			source:   "gemini",
			target:   "openai",
			request:  GeminiToOpenAIRequest,
			response: GeminiToOpenAIResponse,
		},
		{
			name:     "anthropic_to_gemini",
			source:   "anthropic",
			target:   "gemini",
			request:  AnthropicToGeminiRequest,
			response: AnthropicToGeminiResponse,
		},
		{
			name:     "gemini_to_anthropic",
			source:   "gemini",
			target:   "anthropic",
			request:  GeminiToAnthropicRequest,
			response: GeminiToAnthropicResponse,
		},
	}
}

func tokenLimit(value int) *int { return &value }

func portableRequest(includeTokens bool) llm.Request {
	request := llm.Request{
		Model: "client-model",
		Messages: []llm.Message{
			{
				Role: llm.RoleUser,
				Content: []llm.ContentBlock{
					llm.TextBlock{Text: "hello"},
				},
			},
		},
	}
	if includeTokens {
		request.MaxOutputTokens = tokenLimit(256)
	}
	return request
}

func portableResponse() llm.Response {
	return llm.Response{
		ID:         "resp-1",
		Model:      "upstream-model",
		StopReason: llm.StopReasonEndTurn,
		Content:    []llm.ContentBlock{llm.TextBlock{Text: "hi there"}},
		Usage:      llm.Usage{InputTokens: 5, OutputTokens: 3},
	}
}

// TestTranslationMatrixAcceptsPortablePayloads proves every direction converts
// a minimal text-only payload without losing content and without leaking
// provider metadata into the translated result.
func TestTranslationMatrixAcceptsPortablePayloads(t *testing.T) {
	for _, direction := range translationDirections() {
		t.Run(direction.name, func(t *testing.T) {
			request := portableRequest(direction.needsTokens)
			translated, err := direction.request(request)
			if err != nil {
				t.Fatalf("request translation rejected a portable payload: %v", err)
			}
			if translated.Metadata != nil {
				t.Errorf("request metadata = %v, want nil after translation", translated.Metadata)
			}
			if len(translated.Messages) == 0 {
				t.Fatal("request translation dropped all messages")
			}
			if got := firstText(translated.Messages); got != "hello" {
				t.Errorf("message text = %q, want hello", got)
			}

			response := portableResponse()
			translatedResponse, err := direction.response(response)
			if err != nil {
				t.Fatalf("response translation rejected a portable payload: %v", err)
			}
			if translatedResponse.Metadata != nil {
				t.Errorf("response metadata = %v, want nil after translation", translatedResponse.Metadata)
			}
			if got := firstText([]llm.Message{{Content: translatedResponse.Content}}); got != "hi there" {
				t.Errorf("response text = %q, want hi there", got)
			}
		})
	}
}

// TestTranslationMatrixRejectsUnsupportedFeatures pins the strict-boundary
// contract: each direction returns a CompatibilityError (errors.Is
// ErrUnsupported) instead of silently approximating.
func TestTranslationMatrixRejectsUnsupportedFeatures(t *testing.T) {
	cases := []struct {
		name      string
		direction string
		kind      string
		mutate    func(*llm.Request, *llm.Response)
	}{
		{
			name:      "missing_output_tokens",
			direction: "openai_to_anthropic",
			kind:      "request",
			mutate:    func(r *llm.Request, _ *llm.Response) { r.MaxOutputTokens = nil },
		},
		{
			name:      "n_greater_than_one",
			direction: "openai_to_anthropic",
			kind:      "request",
			mutate:    func(r *llm.Request, _ *llm.Response) { r.Metadata = metadata("n", "3") },
		},
		{
			name:      "message_metadata",
			direction: "openai_to_anthropic",
			kind:      "request",
			mutate:    func(r *llm.Request, _ *llm.Response) { r.Messages[0].Metadata = metadata("hidden", "true") },
		},
		{
			name:      "reasoning_usage",
			direction: "openai_to_anthropic",
			kind:      "response",
			mutate:    func(_ *llm.Request, res *llm.Response) { res.Usage.ReasoningTokens = 12 },
		},
		{
			name:      "document_block",
			direction: "anthropic_to_openai",
			kind:      "request",
			mutate: func(r *llm.Request, _ *llm.Response) {
				r.Messages[0].Content = append(r.Messages[0].Content, llm.DocumentBlock{})
			},
		},
		{
			name:      "thinking_block",
			direction: "anthropic_to_openai",
			kind:      "request",
			mutate: func(r *llm.Request, _ *llm.Response) {
				r.Messages[0].Content = append(r.Messages[0].Content, llm.ReasoningBlock{})
			},
		},
		{
			name:      "cache_write_usage",
			direction: "anthropic_to_openai",
			kind:      "response",
			mutate:    func(_ *llm.Request, res *llm.Response) { res.Usage.CacheWriteTokens = 4 },
		},
		{
			name:      "unknown_stop_reason",
			direction: "anthropic_to_openai",
			kind:      "response",
			mutate:    func(_ *llm.Request, res *llm.Response) { res.StopReason = llm.StopReasonUnknown },
		},
		{
			name:      "developer_role",
			direction: "openai_to_gemini",
			kind:      "request",
			mutate: func(r *llm.Request, _ *llm.Response) {
				r.Messages = append(r.Messages, llm.Message{Role: llm.RoleDeveloper, Content: []llm.ContentBlock{llm.TextBlock{Text: "x"}}})
			},
		},
		{
			name:      "parallel_tool_calls",
			direction: "openai_to_gemini",
			kind:      "request",
			mutate: func(r *llm.Request, _ *llm.Response) {
				r.ToolChoice = &llm.ToolChoice{Mode: llm.ToolChoiceAuto, DisableParallel: true}
			},
		},
		{
			name:      "response_media",
			direction: "openai_to_gemini",
			kind:      "response",
			mutate: func(_ *llm.Request, res *llm.Response) {
				res.Content = []llm.ContentBlock{llm.ImageBlock{}}
			},
		},
		{
			name:      "document_block",
			direction: "gemini_to_openai",
			kind:      "request",
			mutate: func(r *llm.Request, _ *llm.Response) {
				r.Messages[0].Content = append(r.Messages[0].Content, llm.DocumentBlock{})
			},
		},
		{
			name:      "reasoning_controls",
			direction: "gemini_to_openai",
			kind:      "request",
			mutate:    func(r *llm.Request, _ *llm.Response) { r.Reasoning = &llm.ReasoningConfig{Enabled: true} },
		},
		{
			name:      "web_search_output",
			direction: "gemini_to_openai",
			kind:      "response",
			mutate: func(_ *llm.Request, res *llm.Response) {
				res.Content = []llm.ContentBlock{llm.WebSearchCallBlock{Queries: []string{"q"}}}
			},
		},
		{
			name:      "thinking_block",
			direction: "anthropic_to_gemini",
			kind:      "request",
			mutate: func(r *llm.Request, _ *llm.Response) {
				r.Messages[0].Content = append(r.Messages[0].Content, llm.ReasoningBlock{})
			},
		},
		{
			name:      "reasoning_controls",
			direction: "anthropic_to_gemini",
			kind:      "request",
			mutate:    func(r *llm.Request, _ *llm.Response) { r.Reasoning = &llm.ReasoningConfig{Enabled: true} },
		},
		{
			name:      "url_citations",
			direction: "anthropic_to_gemini",
			kind:      "response",
			mutate: func(_ *llm.Request, res *llm.Response) {
				res.Content = []llm.ContentBlock{llm.TextBlock{Text: "cited", Citations: []llm.URLCitation{{URL: "https://example.com"}}}}
			},
		},
		{
			name:      "web_search_tool",
			direction: "gemini_to_anthropic",
			kind:      "request",
			mutate: func(r *llm.Request, _ *llm.Response) {
				r.Tools = append(r.Tools, llm.Tool{Kind: llm.ToolKindWebSearch, Name: "google_search"})
			},
		},
		{
			name:      "thinking_block",
			direction: "gemini_to_anthropic",
			kind:      "request",
			mutate: func(r *llm.Request, _ *llm.Response) {
				r.Messages[0].Content = append(r.Messages[0].Content, llm.ReasoningBlock{})
			},
		},
		{
			name:      "thinking_output",
			direction: "gemini_to_anthropic",
			kind:      "response",
			mutate: func(_ *llm.Request, res *llm.Response) {
				res.Content = []llm.ContentBlock{llm.ReasoningBlock{}}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.direction+"/"+tc.kind+"/"+tc.name, func(t *testing.T) {
			direction, ok := findDirection(tc.direction)
			if !ok {
				t.Fatalf("unknown direction %q", tc.direction)
			}
			request := portableRequest(direction.needsTokens)
			response := portableResponse()
			tc.mutate(&request, &response)

			var err error
			if tc.kind == "request" {
				_, err = direction.request(request)
			} else {
				_, err = direction.response(response)
			}
			if err == nil {
				t.Fatal("translation accepted an unsupported feature instead of rejecting it")
			}
			if !errors.Is(err, llm.ErrUnsupported) {
				t.Fatalf("error = %v, want errors.Is(err, llm.ErrUnsupported)", err)
			}
			var compat llm.CompatibilityError
			if !errors.As(err, &compat) {
				t.Fatalf("error = %T, want llm.CompatibilityError", err)
			}
			if compat.Feature == "" {
				t.Error("CompatibilityError.Feature is empty; rejection must name the feature")
			}
		})
	}
}

func TestTranslationNeverReturnsPartialResult(t *testing.T) {
	// Rejected translations must return the zero value so a caller can never
	// accidentally proxy a half-mapped payload upstream.
	request := portableRequest(false) // missing max_tokens for Anthropic
	translated, err := OpenAIToAnthropicRequest(request)
	if err == nil {
		t.Fatal("expected rejection for a missing output-token limit")
	}
	if translated.Model != "" || len(translated.Messages) != 0 {
		t.Errorf("rejected translation returned partial data: %+v", translated)
	}
}

func TestGeminiReasoningTranslatesExplicitLevelsAndThoughtOutput(t *testing.T) {
	request := portableRequest(false)
	request.Reasoning = &llm.ReasoningConfig{Enabled: true, Effort: "high", Summary: "auto"}
	openAI, err := GeminiToOpenAIRequest(request)
	if err != nil {
		t.Fatalf("GeminiToOpenAIRequest: %v", err)
	}
	if openAI.Reasoning == nil || openAI.Reasoning.Effort != "high" {
		t.Fatalf("openAI.Reasoning = %+v, want effort high", openAI.Reasoning)
	}
	anthropic, err := GeminiToAnthropicRequest(request)
	if err != nil {
		t.Fatalf("GeminiToAnthropicRequest: %v", err)
	}
	if anthropic.Reasoning == nil || anthropic.Reasoning.Effort != "high" || anthropic.Reasoning.Mode != "adaptive" {
		t.Fatalf("anthropic.Reasoning = %+v, want adaptive effort high", anthropic.Reasoning)
	}

	response := portableResponse()
	response.Content = append([]llm.ContentBlock{llm.ReasoningBlock{Text: "plan"}}, response.Content...)
	openAIToGemini, err := OpenAIToGeminiResponse(response)
	if err != nil {
		t.Fatalf("OpenAIToGeminiResponse: %v", err)
	}
	if _, ok := openAIToGemini.Content[0].(llm.ReasoningBlock); !ok {
		t.Fatalf("OpenAIToGeminiResponse content = %#v, want leading ReasoningBlock", openAIToGemini.Content)
	}
	anthropicToGemini, err := AnthropicToGeminiResponse(response)
	if err != nil {
		t.Fatalf("AnthropicToGeminiResponse: %v", err)
	}
	if _, ok := anthropicToGemini.Content[0].(llm.ReasoningBlock); !ok {
		t.Fatalf("AnthropicToGeminiResponse content = %#v, want leading ReasoningBlock", anthropicToGemini.Content)
	}

	event := llm.StreamEvent{Type: llm.StreamEventReasoningDelta, Index: 0, ReasoningDelta: "plan"}
	if err := OpenAIToGeminiStreamEvent(event); err != nil {
		t.Fatalf("OpenAIToGeminiStreamEvent(reasoning): %v", err)
	}
	if err := AnthropicToGeminiStreamEvent(event); err != nil {
		t.Fatalf("AnthropicToGeminiStreamEvent(reasoning): %v", err)
	}
}

func metadata(key, value string) map[string]json.RawMessage {
	return map[string]json.RawMessage{key: json.RawMessage(value)}
}

func findDirection(name string) (translationDirection, bool) {
	for _, direction := range translationDirections() {
		if direction.name == name {
			return direction, true
		}
	}
	return translationDirection{}, false
}

func firstText(messages []llm.Message) string {
	for _, message := range messages {
		for _, block := range message.Content {
			if text, ok := block.(llm.TextBlock); ok {
				return text.Text
			}
		}
	}
	return ""
}
