package handler

// openai.codec.handler.go — POST /v1/chat/completions buffered codec:
// request decode, response encode, and the wire structs behind both.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
)

func decodeChatContent(raw json.RawMessage) ([]llm.ContentBlock, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '"' {
		text, err := decodeContentString(raw)
		if err != nil {
			return nil, err
		}
		return []llm.ContentBlock{llm.TextBlock{Text: text}}, nil
	}

	var parts []chatContentPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, fmt.Errorf("decode chat content: %w", err)
	}
	blocks := make([]llm.ContentBlock, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case "text", "input_text":
			blocks = append(blocks, llm.TextBlock{Text: part.Text})
		case "image_url", "input_image":
			if part.ImageURL == nil {
				return nil, fmt.Errorf("image content is missing image_url")
			}
			blocks = append(blocks, llm.ImageBlock{Source: decodeImageURL(part.ImageURL.URL)})
		default:
			return nil, fmt.Errorf("unsupported chat content type %q", part.Type)
		}
	}
	return blocks, nil
}
func decodeContentString(raw json.RawMessage) (string, error) {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return "", fmt.Errorf("decode content string: %w", err)
	}
	return text, nil
}
func encodeChatContent(blocks []llm.ContentBlock) (json.RawMessage, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	if len(blocks) == 1 {
		if text, ok := blocks[0].(llm.TextBlock); ok {
			return json.Marshal(text.Text)
		}
	}

	parts := make([]chatContentPart, 0, len(blocks))
	for _, block := range blocks {
		switch value := block.(type) {
		case llm.TextBlock:
			parts = append(parts, chatContentPart{Type: "text", Text: value.Text})
		case llm.ImageBlock:
			url, err := encodeImageURL(value.Source)
			if err != nil {
				return nil, err
			}
			parts = append(parts, chatContentPart{Type: "image_url", ImageURL: &chatImageURL{URL: url}})
		case llm.DocumentBlock:
			return nil, fmt.Errorf("chat codec does not support document blocks")
		case llm.ReasoningBlock:
			return nil, fmt.Errorf("chat codec does not support reasoning content blocks")
		default:
			return nil, fmt.Errorf("unsupported canonical content block %T", block)
		}
	}
	return json.Marshal(parts)
}
func DecodeChatRequest(data []byte) (llm.Request, error) {
	var wire chatRequest
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Request{}, fmt.Errorf("decode chat request: %w", err)
	}

	metadata, err := chatMetadata(data)
	if err != nil {
		return llm.Request{}, err
	}
	request := llm.Request{
		Model:           wire.Model,
		Temperature:     wire.Temperature,
		TopP:            wire.TopP,
		MaxOutputTokens: wire.MaxCompletionTokens,
		Metadata:        metadata,
	}
	if request.MaxOutputTokens == nil {
		request.MaxOutputTokens = wire.MaxTokens
	}
	if wire.ReasoningEffort != "" {
		request.Reasoning = &llm.ReasoningConfig{Enabled: true, Effort: wire.ReasoningEffort}
	}
	if request.Stop, err = decodeChatStop(wire.Stop); err != nil {
		return llm.Request{}, err
	}
	if err := decodeChatMessages(&request, wire.Messages); err != nil {
		return llm.Request{}, err
	}
	decodeChatTools(&request, wire.Tools)
	if err := decodeChatOptions(&request, wire); err != nil {
		return llm.Request{}, err
	}
	if err := request.Validate(); err != nil {
		return llm.Request{}, fmt.Errorf("validate chat request: %w", err)
	}
	return request, nil
}
func chatMetadata(data []byte) (map[string]json.RawMessage, error) {
	metadata, err := TopLevelMetadata(data,
		"model", "messages", "tools", "tool_choice", "parallel_tool_calls", "max_completion_tokens",
		"max_tokens", "temperature", "top_p", "stop", "response_format", "reasoning_effort",
	)
	if err != nil {
		return nil, fmt.Errorf("decode chat metadata: %w", err)
	}
	if metadata == nil {
		metadata = make(map[string]json.RawMessage)
	}
	return metadata, nil
}
func decodeChatOptions(request *llm.Request, wire chatRequest) error {
	if RawNonNull(wire.ToolChoice) {
		choice, err := decodeChatToolChoice(wire.ToolChoice)
		if err != nil {
			return err
		}
		request.ToolChoice = choice
	}
	if wire.ParallelToolCalls != nil && !*wire.ParallelToolCalls {
		if request.ToolChoice == nil {
			request.ToolChoice = &llm.ToolChoice{Mode: llm.ToolChoiceAuto}
		}
		request.ToolChoice.DisableParallel = true
	}
	if RawNonNull(wire.ResponseFormat) {
		format, err := decodeChatResponseFormat(wire.ResponseFormat)
		if err != nil {
			return err
		}
		request.ResponseFormat = format
	}
	return nil
}
func decodeChatTools(request *llm.Request, tools []chatTool) {
	for _, tool := range tools {
		if tool.Type != "" && tool.Type != "function" {
			continue
		}
		request.Tools = append(request.Tools, llm.Tool{
			Name:        tool.Function.Name,
			Description: tool.Function.Description,
			InputSchema: CloneRaw(tool.Function.Parameters),
		})
	}
}
func EncodeChatRequest(request llm.Request) ([]byte, error) {
	if err := request.Validate(); err != nil {
		return nil, fmt.Errorf("validate canonical request: %w", err)
	}

	wire := chatRequest{
		Model:               request.Model,
		MaxCompletionTokens: request.MaxOutputTokens,
		Temperature:         request.Temperature,
		TopP:                request.TopP,
	}
	if request.Reasoning != nil {
		wire.ReasoningEffort = request.Reasoning.Effort
	}
	for _, message := range request.Messages {
		encoded, err := encodeChatMessage(message)
		if err != nil {
			return nil, err
		}
		wire.Messages = append(wire.Messages, encoded...)
	}
	for _, tool := range request.Tools {
		wire.Tools = append(wire.Tools, chatTool{
			Type: "function",
			Function: chatToolFunction{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  CloneRaw(tool.InputSchema),
			},
		})
	}

	var err error
	if wire.Stop, err = encodeChatStop(request.Stop); err != nil {
		return nil, err
	}
	if wire.ToolChoice, err = encodeChatToolChoice(request.ToolChoice); err != nil {
		return nil, err
	}
	if request.ToolChoice != nil && request.ToolChoice.DisableParallel {
		parallel := false
		wire.ParallelToolCalls = &parallel
	}
	if wire.ResponseFormat, err = encodeChatResponseFormat(request.ResponseFormat); err != nil {
		return nil, err
	}

	known, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode chat request: %w", err)
	}
	return MergeMetadata(known, request.Metadata)
}
func flattenText(blocks []llm.ContentBlock) (string, error) {
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		text, ok := block.(llm.TextBlock)
		if !ok {
			return "", fmt.Errorf("chat tool results currently support text content only")
		}
		parts = append(parts, text.Text)
	}
	return strings.Join(parts, "\n"), nil
}
func decodeImageURL(value string) llm.MediaSource {
	if strings.HasPrefix(value, "data:") {
		if mediaType, data, ok := parseDataURL(value); ok {
			return llm.MediaSource{Type: llm.MediaSourceBase64, MediaType: mediaType, Data: data}
		}
	}
	return llm.MediaSource{Type: llm.MediaSourceURL, URL: value}
}
func encodeImageURL(source llm.MediaSource) (string, error) {
	switch source.Type {
	case llm.MediaSourceURL:
		return source.URL, nil
	case llm.MediaSourceBase64:
		if _, err := base64.StdEncoding.DecodeString(source.Data); err != nil {
			return "", fmt.Errorf("invalid base64 image data: %w", err)
		}
		return "data:" + source.MediaType + ";base64," + source.Data, nil
	default:
		return "", fmt.Errorf("chat codec does not support media source %q", source.Type)
	}
}
func parseDataURL(value string) (string, string, bool) {
	header, data, ok := strings.Cut(value, ",")
	if !ok || !strings.HasSuffix(header, ";base64") {
		return "", "", false
	}
	mediaType := strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64")
	if mediaType == "" || data == "" {
		return "", "", false
	}
	return mediaType, data, true
}
func decodeChatMessages(request *llm.Request, messages []chatMessage) error {
	for _, message := range messages {
		decoded, err := decodeChatMessage(message)
		if err != nil {
			return err
		}
		request.Messages = append(request.Messages, decoded...)
	}
	return nil
}
func decodeChatMessage(message chatMessage) ([]llm.Message, error) {
	if message.Role == "tool" {
		text, err := decodeContentString(message.Content)
		if err != nil {
			return nil, err
		}
		return []llm.Message{{
			Role: llm.RoleUser,
			Content: []llm.ContentBlock{llm.ToolResultBlock{
				ToolCallID: message.ToolCallID,
				Content:    []llm.ContentBlock{llm.TextBlock{Text: text}},
			}},
		}}, nil
	}

	role, err := decodeChatRole(message.Role)
	if err != nil {
		return nil, err
	}
	blocks, err := decodeChatContent(message.Content)
	if err != nil {
		return nil, err
	}
	if message.ReasoningContent != "" {
		blocks = append([]llm.ContentBlock{llm.ReasoningBlock{Text: message.ReasoningContent}}, blocks...)
	}
	for _, call := range message.ToolCalls {
		arguments := []byte(call.Function.Arguments)
		if len(arguments) == 0 {
			arguments = []byte(`{}`)
		}
		blocks = append(blocks, llm.ToolCallBlock{ID: call.ID, Name: call.Function.Name, Arguments: arguments})
	}
	return []llm.Message{{Role: role, Name: message.Name, Content: blocks}}, nil
}
func encodeChatMessage(message llm.Message) ([]chatMessage, error) {
	var normal []llm.ContentBlock
	var results []llm.ToolResultBlock
	var calls []chatToolCall
	var reasoning strings.Builder
	for _, block := range message.Content {
		switch value := block.(type) {
		case llm.ToolResultBlock:
			results = append(results, value)
		case llm.ToolCallBlock:
			calls = append(calls, chatToolCall{
				ID:       value.ID,
				Type:     "function",
				Function: chatToolFunction{Name: value.Name, Arguments: string(value.Arguments)},
			})
		case llm.ReasoningBlock:
			reasoning.WriteString(value.Text)
		default:
			normal = append(normal, block)
		}
	}

	var encoded []chatMessage
	if len(normal) != 0 || len(calls) != 0 || len(results) == 0 {
		content, err := encodeChatContent(normal)
		if err != nil {
			return nil, err
		}
		encoded = append(encoded, chatMessage{
			Role: string(message.Role), Name: message.Name, Content: content,
			ReasoningContent: reasoning.String(), ToolCalls: calls,
		})
	}
	for _, result := range results {
		text, err := flattenText(result.Content)
		if err != nil {
			return nil, err
		}
		content, _ := json.Marshal(text)
		encoded = append(encoded, chatMessage{Role: "tool", ToolCallID: result.ToolCallID, Content: content})
	}
	return encoded, nil
}

var chatRoles = map[string]llm.Role{
	"system":    llm.RoleSystem,
	"developer": llm.RoleDeveloper,
	"user":      llm.RoleUser,
	"assistant": llm.RoleAssistant,
}

func decodeChatRole(role string) (llm.Role, error) {
	return DecodeRole(role, "chat", chatRoles)
}
func decodeChatToolChoice(raw json.RawMessage) (*llm.ToolChoice, error) {
	var mode string
	if err := json.Unmarshal(raw, &mode); err == nil {
		switch mode {
		case "auto":
			return &llm.ToolChoice{Mode: llm.ToolChoiceAuto}, nil
		case "required":
			return &llm.ToolChoice{Mode: llm.ToolChoiceRequired}, nil
		case "none":
			return &llm.ToolChoice{Mode: llm.ToolChoiceNone}, nil
		}
	}
	var named struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &named); err != nil || named.Type != "function" || named.Function.Name == "" {
		return nil, fmt.Errorf("unsupported chat tool_choice")
	}
	return &llm.ToolChoice{Mode: llm.ToolChoiceNamed, Name: named.Function.Name}, nil
}
func encodeChatToolChoice(choice *llm.ToolChoice) (json.RawMessage, error) {
	if choice == nil {
		return nil, nil
	}
	switch choice.Mode {
	case llm.ToolChoiceAuto, llm.ToolChoiceRequired, llm.ToolChoiceNone:
		return json.Marshal(string(choice.Mode))
	case llm.ToolChoiceNamed:
		return json.Marshal(map[string]any{"type": "function", "function": map[string]string{"name": choice.Name}})
	default:
		return nil, fmt.Errorf("unsupported canonical tool choice %q", choice.Mode)
	}
}
func decodeChatStop(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return []string{single}, nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		return nil, fmt.Errorf("decode chat stop: %w", err)
	}
	return many, nil
}
func encodeChatStop(stop []string) (json.RawMessage, error) {
	if len(stop) == 0 {
		return nil, nil
	}
	if len(stop) == 1 {
		return json.Marshal(stop[0])
	}
	return json.Marshal(stop)
}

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
	return MergeMetadata(known, response.Metadata)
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
	return DecodeStopReason(reason, chatFinishReasons)
}
func encodeChatFinishReason(reason llm.StopReason) (string, error) {
	return EncodeStopReason(reason, "for OpenAI chat response", chatFinishReasonValues)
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
func decodeChatResponseFormat(raw json.RawMessage) (*llm.ResponseFormat, error) {
	var format struct {
		Type       string `json:"type"`
		JSONSchema struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Schema      json.RawMessage `json:"schema"`
			Strict      bool            `json:"strict"`
		} `json:"json_schema"`
	}
	if err := json.Unmarshal(raw, &format); err != nil {
		return nil, fmt.Errorf("decode response_format: %w", err)
	}
	if format.Type != "json_schema" {
		return nil, nil
	}
	return &llm.ResponseFormat{
		Name:        format.JSONSchema.Name,
		Description: format.JSONSchema.Description,
		JSONSchema:  CloneRaw(format.JSONSchema.Schema),
		Strict:      format.JSONSchema.Strict,
	}, nil
}
func encodeChatResponseFormat(format *llm.ResponseFormat) (json.RawMessage, error) {
	if format == nil {
		return nil, nil
	}
	name := format.Name
	if name == "" {
		name = "structured_output"
	}
	return json.Marshal(map[string]any{
		"type": "json_schema",
		"json_schema": map[string]any{
			"name":        name,
			"description": format.Description,
			"schema":      json.RawMessage(format.JSONSchema),
			"strict":      format.Strict,
		},
	})
}

type chatRequest struct {
	Model               string          `json:"model"`
	Messages            []chatMessage   `json:"messages"`
	Tools               []chatTool      `json:"tools,omitempty"`
	ToolChoice          json.RawMessage `json:"tool_choice,omitempty"`
	ParallelToolCalls   *bool           `json:"parallel_tool_calls,omitempty"`
	MaxCompletionTokens *int            `json:"max_completion_tokens,omitempty"`
	MaxTokens           *int            `json:"max_tokens,omitempty"`
	Temperature         *float64        `json:"temperature,omitempty"`
	TopP                *float64        `json:"top_p,omitempty"`
	Stop                json.RawMessage `json:"stop,omitempty"`
	ResponseFormat      json.RawMessage `json:"response_format,omitempty"`
	ReasoningEffort     string          `json:"reasoning_effort,omitempty"`
}
type chatMessage struct {
	Role             string          `json:"role"`
	Name             string          `json:"name,omitempty"`
	Content          json.RawMessage `json:"content,omitempty"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
	ToolCalls        []chatToolCall  `json:"tool_calls,omitempty"`
	ToolCallID       string          `json:"tool_call_id,omitempty"`
}
type chatContentPart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *chatImageURL `json:"image_url,omitempty"`
}
type chatImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}
type chatToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function chatToolFunction `json:"function"`
}
type chatToolFunction struct {
	Name        string          `json:"name"`
	Arguments   string          `json:"arguments,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Description string          `json:"description,omitempty"`
	Strict      bool            `json:"strict,omitempty"`
}
type chatTool struct {
	Type     string           `json:"type"`
	Function chatToolFunction `json:"function"`
}
