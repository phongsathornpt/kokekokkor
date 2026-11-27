package llm

import (
	"errors"
	"math"
	"testing"
)

func float64Ptr(value float64) *float64 { return &value }

func intPtr(value int) *int { return &value }

// morphRequest builds the smallest valid request carrying one content block so
// a failure points at the block, not at the surrounding envelope.
func morphRequest(block ContentBlock) Request {
	return Request{
		Model:    "test-model",
		Messages: []Message{{Role: RoleUser, Content: []ContentBlock{block}}},
	}
}

func TestValidateAcceptsAudioBlock(t *testing.T) {
	request := morphRequest(AudioBlock{MediaType: "audio/pcm;rate=24000"})
	if err := request.Validate(); err != nil {
		t.Fatalf("audio block rejected: %v", err)
	}
}

func TestValidateRejectsAudioBlockWithoutMediaType(t *testing.T) {
	request := morphRequest(AudioBlock{})
	if err := request.Validate(); !errors.Is(err, ErrInvalidContent) {
		t.Fatalf("want ErrInvalidContent, got %v", err)
	}
}

func TestValidateAudioBlockWholeRequestAccepted(t *testing.T) {
	// The original regression: AudioBlock fell through to the default branch and
	// every audio-carrying request failed validation.
	request := Request{
		Model: "test-model",
		Messages: []Message{
			{Role: RoleUser, Content: []ContentBlock{TextBlock{Text: "transcribe"}, AudioBlock{MediaType: "audio/wav"}}},
			{Role: RoleAssistant, Content: []ContentBlock{TextBlock{Text: "ok"}}},
		},
	}
	if err := request.Validate(); err != nil {
		t.Fatalf("mixed audio request rejected: %v", err)
	}
}

func TestValidateNumericBounds(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*Request)
		wantErr bool
	}{
		{name: "max tokens zero", mutate: func(r *Request) { r.MaxOutputTokens = intPtr(0) }, wantErr: true},
		{name: "max tokens negative", mutate: func(r *Request) { r.MaxOutputTokens = intPtr(-1) }, wantErr: true},
		{name: "max tokens positive", mutate: func(r *Request) { r.MaxOutputTokens = intPtr(16) }},
		{name: "temperature negative", mutate: func(r *Request) { r.Temperature = float64Ptr(-0.1) }, wantErr: true},
		{name: "temperature NaN", mutate: func(r *Request) { r.Temperature = float64Ptr(math.NaN()) }, wantErr: true},
		{name: "temperature +Inf", mutate: func(r *Request) { r.Temperature = float64Ptr(math.Inf(1)) }, wantErr: true},
		{name: "temperature zero", mutate: func(r *Request) { r.Temperature = float64Ptr(0) }},
		{name: "temperature two", mutate: func(r *Request) { r.Temperature = float64Ptr(2) }},
		{name: "top_p zero", mutate: func(r *Request) { r.TopP = float64Ptr(0) }, wantErr: true},
		{name: "top_p negative", mutate: func(r *Request) { r.TopP = float64Ptr(-0.5) }, wantErr: true},
		{name: "top_p above one", mutate: func(r *Request) { r.TopP = float64Ptr(1.5) }, wantErr: true},
		{name: "top_p NaN", mutate: func(r *Request) { r.TopP = float64Ptr(math.NaN()) }, wantErr: true},
		{name: "top_p exactly one", mutate: func(r *Request) { r.TopP = float64Ptr(1) }},
		{name: "reasoning budget negative", mutate: func(r *Request) { r.Reasoning = &ReasoningConfig{BudgetTokens: -1} }, wantErr: true},
		{name: "reasoning budget zero", mutate: func(r *Request) { r.Reasoning = &ReasoningConfig{BudgetTokens: 0} }},
		{name: "reasoning budget positive", mutate: func(r *Request) { r.Reasoning = &ReasoningConfig{BudgetTokens: 512} }},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			request := morphRequest(TextBlock{Text: "hi"})
			testCase.mutate(&request)
			err := request.Validate()
			if testCase.wantErr && err == nil {
				t.Fatal("want error, got nil")
			}
			if !testCase.wantErr && err != nil {
				t.Fatalf("want nil error, got %v", err)
			}
		})
	}
}

func TestValidateNamedToolChoiceMustBeDeclared(t *testing.T) {
	declared := Tool{Kind: ToolKindFunction, Name: "lookup", InputSchema: []byte(`{"type":"object"}`)}

	declaredRequest := morphRequest(TextBlock{Text: "hi"})
	declaredRequest.Tools = []Tool{declared}
	declaredRequest.ToolChoice = &ToolChoice{Mode: ToolChoiceNamed, Name: "lookup"}
	if err := declaredRequest.Validate(); err != nil {
		t.Fatalf("declared named tool choice rejected: %v", err)
	}

	undeclaredRequest := morphRequest(TextBlock{Text: "hi"})
	undeclaredRequest.Tools = []Tool{declared}
	undeclaredRequest.ToolChoice = &ToolChoice{Mode: ToolChoiceNamed, Name: "missing"}
	if err := undeclaredRequest.Validate(); err == nil {
		t.Fatal("undeclared named tool choice accepted")
	}

	emptyNameRequest := morphRequest(TextBlock{Text: "hi"})
	emptyNameRequest.ToolChoice = &ToolChoice{Mode: ToolChoiceNamed}
	if err := emptyNameRequest.Validate(); err == nil {
		t.Fatal("named tool choice with empty name accepted")
	}
}

func TestValidateModesWithoutToolsStillAllowed(t *testing.T) {
	for _, mode := range []ToolChoiceMode{ToolChoiceAuto, ToolChoiceRequired, ToolChoiceNone} {
		request := morphRequest(TextBlock{Text: "hi"})
		request.ToolChoice = &ToolChoice{Mode: mode}
		if err := request.Validate(); err != nil {
			t.Fatalf("mode %q rejected: %v", mode, err)
		}
	}
}
