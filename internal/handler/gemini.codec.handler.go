package handler

// gemini.codec.handler.go — :generateContent / :streamGenerateContent
// codecs: request decode, response encode, part/tool/usage mapping, and
// the wire structs behind them.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
)

func decodeGeminiParts(parts []geminiPart, messageIndex int, callNames map[string]string) ([]llm.ContentBlock, map[string]json.RawMessage, error) {
	blocks := make([]llm.ContentBlock, 0, len(parts))
	var metadata map[string]json.RawMessage
	for i, part := range parts {
		if part.Text != nil {
			if part.Thought {
				blocks = append(blocks, llm.ReasoningBlock{Text: *part.Text, Signature: part.ThoughtSignature})
			} else {
				blocks = append(blocks, llm.TextBlock{Text: *part.Text})
			}
			continue
		}
		if part.InlineData != nil {
			source := llm.MediaSource{Type: llm.MediaSourceBase64, MediaType: part.InlineData.MIMEType, Data: part.InlineData.Data}
			if strings.HasPrefix(part.InlineData.MIMEType, "image/") {
				blocks = append(blocks, llm.ImageBlock{Source: source})
			} else {
				blocks = append(blocks, llm.DocumentBlock{Source: source})
			}
			continue
		}
		if part.FileData != nil {
			source := llm.MediaSource{Type: llm.MediaSourceURL, URL: part.FileData.FileURI, MediaType: part.FileData.MIMEType}
			if strings.HasPrefix(part.FileData.MIMEType, "image/") {
				blocks = append(blocks, llm.ImageBlock{Source: source})
			} else {
				blocks = append(blocks, llm.DocumentBlock{Source: source})
			}
			continue
		}
		if part.FunctionCall != nil {
			id := part.FunctionCall.ID
			if id == "" {
				id = fmt.Sprintf("gemini_call_%d_%d", messageIndex, i)
			}
			args := part.FunctionCall.Args
			if len(args) == 0 {
				args = json.RawMessage(`{}`)
			}
			if !isJSONObject(args) {
				return nil, nil, fmt.Errorf("Gemini function call %q args must be a JSON object", part.FunctionCall.Name)
			}
			blocks = append(blocks, llm.ToolCallBlock{ID: id, Name: part.FunctionCall.Name, Arguments: append(json.RawMessage(nil), args...)})
			if callNames != nil {
				callNames[part.FunctionCall.Name] = id
			}
			continue
		}
		if part.FunctionResponse != nil {
			id := part.FunctionResponse.ID
			if id == "" && callNames != nil {
				id = callNames[part.FunctionResponse.Name]
			}
			if id == "" {
				return nil, nil, fmt.Errorf("Gemini function response %q has no call id and no matching prior call", part.FunctionResponse.Name)
			}
			text, isError, err := decodeToolResultResponse(part.FunctionResponse.Response)
			if err != nil {
				return nil, nil, fmt.Errorf("Gemini function response %q: %w", part.FunctionResponse.Name, err)
			}
			blocks = append(blocks, llm.ToolResultBlock{ToolCallID: id, Content: []llm.ContentBlock{llm.TextBlock{Text: text}}, IsError: isError})
			continue
		}

		raw, _ := json.Marshal(part)
		metadata = PutMetadata(metadata, fmt.Sprintf("gemini.part.%d", i), raw)
	}
	return blocks, metadata, nil
}
func encodeGeminiParts(blocks []llm.ContentBlock, callNames map[string]string) ([]geminiPart, error) {
	parts := make([]geminiPart, 0, len(blocks))
	for _, block := range blocks {
		switch value := block.(type) {
		case llm.TextBlock:
			text := value.Text
			parts = append(parts, geminiPart{Text: &text})
		case llm.ImageBlock:
			switch value.Source.Type {
			case llm.MediaSourceBase64:
				parts = append(parts, geminiPart{InlineData: &geminiBlob{MIMEType: value.Source.MediaType, Data: value.Source.Data}})
			case llm.MediaSourceURL:
				parts = append(parts, geminiPart{FileData: &geminiFileData{MIMEType: value.Source.MediaType, FileURI: value.Source.URL}})
			default:
				return nil, fmt.Errorf("image source %q cannot be encoded for Gemini", value.Source.Type)
			}
		case llm.DocumentBlock:
			switch value.Source.Type {
			case llm.MediaSourceBase64:
				parts = append(parts, geminiPart{InlineData: &geminiBlob{MIMEType: value.Source.MediaType, Data: value.Source.Data}})
			case llm.MediaSourceURL:
				parts = append(parts, geminiPart{FileData: &geminiFileData{MIMEType: value.Source.MediaType, FileURI: value.Source.URL}})
			default:
				return nil, fmt.Errorf("document source %q cannot be encoded for Gemini", value.Source.Type)
			}
		case llm.ToolCallBlock:
			if !isJSONObject(value.Arguments) {
				return nil, fmt.Errorf("tool call %q arguments must be a JSON object for Gemini", value.Name)
			}
			parts = append(parts, geminiPart{FunctionCall: &geminiFunctionCall{ID: value.ID, Name: value.Name, Args: append(json.RawMessage(nil), value.Arguments...)}})
			if callNames != nil {
				callNames[value.ID] = value.Name
			}
		case llm.ToolResultBlock:
			name := ""
			if callNames != nil {
				name = callNames[value.ToolCallID]
			}
			if name == "" {
				return nil, fmt.Errorf("tool result %q has no matching tool-call name for Gemini", value.ToolCallID)
			}
			response, err := encodeToolResultResponse(value)
			if err != nil {
				return nil, err
			}
			parts = append(parts, geminiPart{FunctionResponse: &geminiFunctionResponse{ID: value.ToolCallID, Name: name, Response: response}})
		case llm.ReasoningBlock:
			text := value.Text
			parts = append(parts, geminiPart{Text: &text, Thought: true, ThoughtSignature: value.Signature})
		default:
			return nil, fmt.Errorf("content block %T cannot be encoded for Gemini", block)
		}
	}
	return parts, nil
}
func encodeToolResultResponse(result llm.ToolResultBlock) (json.RawMessage, error) {
	if len(result.Content) != 1 {
		return nil, fmt.Errorf("tool result %q must contain exactly one text block for Gemini", result.ToolCallID)
	}
	text, ok := result.Content[0].(llm.TextBlock)
	if !ok {
		return nil, fmt.Errorf("tool result %q must contain text for Gemini", result.ToolCallID)
	}
	if result.IsError {
		encoded, err := json.Marshal(map[string]string{"error": text.Text})
		if err != nil {
			return nil, err
		}
		return encoded, nil
	}
	raw := json.RawMessage(text.Text)
	if isJSONObject(raw) {
		return append(json.RawMessage(nil), raw...), nil
	}
	encoded, err := json.Marshal(map[string]string{"output": text.Text})
	if err != nil {
		return nil, err
	}
	return encoded, nil
}
func decodeToolResultResponse(raw json.RawMessage) (string, bool, error) {
	if len(raw) == 0 {
		return "{}", false, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return "", false, err
	}
	if errorValue, ok := object["error"]; ok {
		if len(object) == 1 {
			var text string
			if json.Unmarshal(errorValue, &text) == nil {
				return text, true, nil
			}
		}
		encoded, err := compactJSON(raw)
		return encoded, true, err
	}
	encoded, err := compactJSON(raw)
	return encoded, false, err
}
func isJSONObject(raw json.RawMessage) bool {
	if len(raw) == 0 || !json.Valid(raw) {
		return false
	}
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && object != nil
}
func compactJSON(raw json.RawMessage) (string, error) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

type generateContentRequest struct {
	Contents          []geminiContent         `json:"contents"`
	Tools             []geminiTool            `json:"tools,omitempty"`
	ToolConfig        *geminiToolConfig       `json:"toolConfig,omitempty"`
	SystemInstruction *geminiContent          `json:"systemInstruction,omitempty"`
	GenerationConfig  *geminiGenerationConfig `json:"generationConfig,omitempty"`
}
type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}
type geminiPart struct {
	Text             *string                 `json:"text,omitempty"`
	InlineData       *geminiBlob             `json:"inlineData,omitempty"`
	FileData         *geminiFileData         `json:"fileData,omitempty"`
	FunctionCall     *geminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *geminiFunctionResponse `json:"functionResponse,omitempty"`
	Thought          bool                    `json:"thought,omitempty"`
	ThoughtSignature string                  `json:"thoughtSignature,omitempty"`
}
type geminiBlob struct {
	MIMEType string `json:"mimeType"`
	Data     string `json:"data"`
}
type geminiFileData struct {
	MIMEType string `json:"mimeType,omitempty"`
	FileURI  string `json:"fileUri"`
}
type geminiFunctionCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}
type geminiFunctionResponse struct {
	ID       string          `json:"id,omitempty"`
	Name     string          `json:"name"`
	Response json.RawMessage `json:"response"`
}
type geminiTool struct {
	FunctionDeclarations []geminiFunctionDeclaration `json:"functionDeclarations,omitempty"`
	GoogleSearch         json.RawMessage             `json:"googleSearch,omitempty"`
}
type geminiFunctionDeclaration struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}
type geminiToolConfig struct {
	FunctionCallingConfig *geminiFunctionCallingConfig `json:"functionCallingConfig,omitempty"`
}
type geminiFunctionCallingConfig struct {
	Mode                 string   `json:"mode,omitempty"`
	AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
}
type geminiGenerationConfig struct {
	MaxOutputTokens *int                  `json:"maxOutputTokens,omitempty"`
	Temperature     *float64              `json:"temperature,omitempty"`
	TopP            *float64              `json:"topP,omitempty"`
	StopSequences   []string              `json:"stopSequences,omitempty"`
	ThinkingConfig  *geminiThinkingConfig `json:"thinkingConfig,omitempty"`
	ResponseFormat  json.RawMessage       `json:"responseFormat,omitempty"`
}
type geminiThinkingConfig struct {
	IncludeThoughts *bool  `json:"includeThoughts,omitempty"`
	ThinkingBudget  *int   `json:"thinkingBudget,omitempty"`
	ThinkingLevel   string `json:"thinkingLevel,omitempty"`
}
type generateContentResponse struct {
	Candidates    []geminiCandidate    `json:"candidates"`
	UsageMetadata *geminiUsageMetadata `json:"usageMetadata,omitempty"`
	ModelVersion  string               `json:"modelVersion,omitempty"`
	ResponseID    string               `json:"responseId,omitempty"`
}
type geminiCandidate struct {
	Content      geminiContent `json:"content"`
	FinishReason string        `json:"finishReason,omitempty"`
}
type geminiUsageMetadata struct {
	PromptTokenCount        int64 `json:"promptTokenCount,omitempty"`
	CandidatesTokenCount    int64 `json:"candidatesTokenCount,omitempty"`
	CachedContentTokenCount int64 `json:"cachedContentTokenCount,omitempty"`
	ThoughtsTokenCount      int64 `json:"thoughtsTokenCount,omitempty"`
	TotalTokenCount         int64 `json:"totalTokenCount,omitempty"`
}

var (
	errLiveSetupRequired = errors.New("Gemini Live setup must be sent before content")
	errLiveSetupAlready  = errors.New("Gemini Live setup is immutable after the first message")
)

func DecodeGenerateContentResponse(data []byte) (llm.Response, error) {
	var wire generateContentResponse
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Response{}, fmt.Errorf("decode Gemini generateContent response: %w", err)
	}
	var topObject map[string]json.RawMessage
	if err := json.Unmarshal(data, &topObject); err != nil {
		return llm.Response{}, err
	}
	metadata, err := MetadataFromObject(topObject,
		[]string{"candidates", "usageMetadata", "modelVersion", "responseId"},
		map[string][]string{
			"usageMetadata": {"promptTokenCount", "candidatesTokenCount", "cachedContentTokenCount", "thoughtsTokenCount", "totalTokenCount"},
		})
	if err != nil {
		return llm.Response{}, err
	}
	if len(wire.Candidates) != 1 {
		return llm.Response{}, fmt.Errorf("Gemini response has %d candidates; cross-protocol translation requires exactly one", len(wire.Candidates))
	}
	candidate := wire.Candidates[0]
	var envelope struct {
		Candidates []json.RawMessage `json:"candidates"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return llm.Response{}, fmt.Errorf("decode Gemini candidate metadata: %w", err)
	}
	var candidateMetadata map[string]json.RawMessage
	if len(envelope.Candidates) == 1 {
		candidateMetadata, err = TopLevelMetadata(envelope.Candidates[0], "content", "finishReason")
		if err != nil {
			return llm.Response{}, err
		}
	}
	content, partMetadata, err := decodeGeminiParts(candidate.Content.Parts, 0, make(map[string]string))
	if err != nil {
		return llm.Response{}, fmt.Errorf("decode Gemini candidate: %w", err)
	}
	for key, value := range partMetadata {
		metadata = PutMetadata(metadata, key, value)
	}
	if raw := candidateMetadata["groundingMetadata"]; len(raw) != 0 {
		grounded, consumed, err := applyGeminiGrounding(content, raw)
		if err != nil {
			return llm.Response{}, err
		}
		content = grounded
		if consumed {
			delete(candidateMetadata, "groundingMetadata")
		}
	}
	if len(candidateMetadata) != 0 {
		raw, err := json.Marshal(candidateMetadata)
		if err != nil {
			return llm.Response{}, err
		}
		metadata = PutMetadata(metadata, "gemini.candidate", raw)
	}
	response := llm.Response{
		ID:         wire.ResponseID,
		Model:      wire.ModelVersion,
		Content:    content,
		StopReason: decodeGeminiFinishReason(candidate.FinishReason, content),
		Metadata:   metadata,
	}
	if wire.UsageMetadata != nil {
		response.Usage = usageFromMetadata(wire.UsageMetadata)
	}
	return response, nil
}
func EncodeGenerateContentResponse(response llm.Response) ([]byte, error) {
	parts, err := encodeGeminiParts(response.Content, make(map[string]string))
	if err != nil {
		return nil, fmt.Errorf("encode Gemini response content: %w", err)
	}
	finishReason, err := encodeGeminiFinishReason(response.StopReason)
	if err != nil {
		return nil, err
	}
	wire := generateContentResponse{
		Candidates: []geminiCandidate{{
			Content:      geminiContent{Role: "model", Parts: parts},
			FinishReason: finishReason,
		}},
		UsageMetadata: usageMetadata(response.Usage),
		ModelVersion:  response.Model,
		ResponseID:    response.ID,
	}
	data, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode Gemini generateContent response: %w", err)
	}
	return data, nil
}

var geminiFinishReasons = map[string]llm.StopReason{
	"":                   llm.StopReasonEndTurn,
	"STOP":               llm.StopReasonEndTurn,
	"MAX_TOKENS":         llm.StopReasonMaxTokens,
	"SAFETY":             llm.StopReasonContentBlock,
	"RECITATION":         llm.StopReasonContentBlock,
	"BLOCKLIST":          llm.StopReasonContentBlock,
	"PROHIBITED_CONTENT": llm.StopReasonContentBlock,
	"SPII":               llm.StopReasonContentBlock,
}
var geminiFinishReasonValues = map[llm.StopReason]string{
	llm.StopReasonEndTurn:      "STOP",
	llm.StopReasonStopSequence: "STOP",
	llm.StopReasonToolUse:      "STOP",
	llm.StopReasonMaxTokens:    "MAX_TOKENS",
	llm.StopReasonContentBlock: "SAFETY",
}

func decodeGeminiFinishReason(reason string, content []llm.ContentBlock) llm.StopReason {
	for _, block := range content {
		if _, ok := block.(llm.ToolCallBlock); ok {
			return llm.StopReasonToolUse
		}
	}
	return DecodeStopReason(reason, geminiFinishReasons)
}
func encodeGeminiFinishReason(reason llm.StopReason) (string, error) {
	return EncodeStopReason(reason, "for Gemini", geminiFinishReasonValues)
}
func usageFromMetadata(metadata *geminiUsageMetadata) llm.Usage {
	return llm.Usage{
		InputTokens:     metadata.PromptTokenCount,
		OutputTokens:    metadata.CandidatesTokenCount,
		CacheReadTokens: metadata.CachedContentTokenCount,
		ReasoningTokens: metadata.ThoughtsTokenCount,
	}
}
func usageMetadata(usage llm.Usage) *geminiUsageMetadata {
	return &geminiUsageMetadata{
		PromptTokenCount:        usage.InputTokens,
		CandidatesTokenCount:    usage.OutputTokens,
		CachedContentTokenCount: usage.CacheReadTokens,
		ThoughtsTokenCount:      usage.ReasoningTokens,
		TotalTokenCount:         usage.InputTokens + usage.OutputTokens,
	}
}
func applyGeminiGrounding(content []llm.ContentBlock, raw json.RawMessage) ([]llm.ContentBlock, bool, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, false, fmt.Errorf("decode Gemini groundingMetadata: %w", err)
	}
	for key := range object {
		if key != "groundingChunks" && key != "groundingSupports" && key != "webSearchQueries" {
			return content, false, nil
		}
	}

	var grounding struct {
		WebSearchQueries []string `json:"webSearchQueries"`
		Chunks           []struct {
			Web *struct {
				URI   string `json:"uri"`
				Title string `json:"title"`
			} `json:"web,omitempty"`
		} `json:"groundingChunks"`
		Supports []struct {
			GroundingChunkIndices []int `json:"groundingChunkIndices"`
			Segment               struct {
				PartIndex  int `json:"partIndex"`
				StartIndex int `json:"startIndex"`
				EndIndex   int `json:"endIndex"`
			} `json:"segment"`
		} `json:"groundingSupports"`
	}
	if err := json.Unmarshal(raw, &grounding); err != nil {
		return nil, false, fmt.Errorf("decode Gemini grounding metadata: %w", err)
	}

	out := append([]llm.ContentBlock(nil), content...)
	runeTables := make(map[int][]int, len(out))
	for _, support := range grounding.Supports {
		if support.Segment.PartIndex < 0 || support.Segment.PartIndex >= len(out) {
			return nil, false, fmt.Errorf("Gemini grounding segment partIndex %d is out of range", support.Segment.PartIndex)
		}
		text, ok := out[support.Segment.PartIndex].(llm.TextBlock)
		if !ok {
			return nil, false, fmt.Errorf("Gemini grounding segment references non-text part %d", support.Segment.PartIndex)
		}
		table, ok := runeTables[support.Segment.PartIndex]
		if !ok {
			table = buildRunePrefixTable(text.Text)
			runeTables[support.Segment.PartIndex] = table
		}
		start, err := runeIndexFromPrefixTable(text.Text, table, support.Segment.StartIndex)
		if err != nil {
			return nil, false, err
		}
		end, err := runeIndexFromPrefixTable(text.Text, table, support.Segment.EndIndex)
		if err != nil {
			return nil, false, err
		}
		for _, index := range support.GroundingChunkIndices {
			if index < 0 || index >= len(grounding.Chunks) || grounding.Chunks[index].Web == nil || grounding.Chunks[index].Web.URI == "" {
				return content, false, nil
			}
			web := grounding.Chunks[index].Web
			text.Citations = append(text.Citations, llm.URLCitation{
				StartIndex: start,
				EndIndex:   end,
				URL:        web.URI,
				Title:      web.Title,
			})
		}
		out[support.Segment.PartIndex] = text
	}
	if len(grounding.WebSearchQueries) != 0 {
		out = append([]llm.ContentBlock{llm.WebSearchCallBlock{
			Queries: append([]string(nil), grounding.WebSearchQueries...),
		}}, out...)
	}
	return out, true, nil
}

// buildRunePrefixTable returns prefix[i], the rune count of text[:i], for
// every byte index i. One table per text part makes repeated grounding offset
// lookups O(1) instead of re-scanning the prefix on every segment.
func buildRunePrefixTable(text string) []int {
	prefix := make([]int, len(text)+1)
	count := 0
	for i := 0; i < len(text); {
		prefix[i] = count
		_, width := utf8.DecodeRuneInString(text[i:])
		if width < 1 {
			width = 1
		}
		count++
		for j := 1; j < width && i+j <= len(text); j++ {
			prefix[i+j] = count - 1
		}
		i += width
	}
	prefix[len(text)] = count
	return prefix
}
func runeIndexFromPrefixTable(text string, prefix []int, offset int) (int, error) {
	if offset < 0 || offset > len(text) {
		return 0, fmt.Errorf("Gemini grounding byte offset %d is out of range", offset)
	}
	if len(prefix) != len(text)+1 {
		return runeIndexForByteOffsetSlow(text, offset)
	}
	if offset != len(text) && offset > 0 && (text[offset]&0xc0) == 0x80 {
		return 0, fmt.Errorf("Gemini grounding byte offset %d splits a UTF-8 code point", offset)
	}
	return prefix[offset], nil
}
func runeIndexForByteOffsetSlow(text string, offset int) (int, error) {
	if offset < 0 || offset > len(text) {
		return 0, fmt.Errorf("Gemini grounding byte offset %d is out of range", offset)
	}
	if offset != len(text) && offset > 0 && (text[offset]&0xc0) == 0x80 {
		return 0, fmt.Errorf("Gemini grounding byte offset %d splits a UTF-8 code point", offset)
	}
	return len([]rune(text[:offset])), nil
}
func decodeGeminiResponseFormat(raw json.RawMessage) (*llm.ResponseFormat, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return nil, fmt.Errorf("decode Gemini responseFormat: %w", err)
	}
	textRaw, ok := object["text"]
	if !ok || len(object) != 1 {
		return nil, fmt.Errorf("Gemini responseFormat translation supports text output only")
	}
	var text struct {
		MIMEType string          `json:"mimeType"`
		Schema   json.RawMessage `json:"schema"`
	}
	if err := json.Unmarshal(textRaw, &text); err != nil {
		return nil, fmt.Errorf("decode Gemini responseFormat.text: %w", err)
	}
	if text.MIMEType != "APPLICATION_JSON" && text.MIMEType != "application/json" {
		return nil, fmt.Errorf("unsupported Gemini responseFormat text mimeType %q", text.MIMEType)
	}
	if len(text.Schema) == 0 || !json.Valid(text.Schema) {
		return nil, fmt.Errorf("Gemini JSON responseFormat requires a valid schema")
	}
	return &llm.ResponseFormat{JSONSchema: append(json.RawMessage(nil), text.Schema...), Strict: true}, nil
}
func encodeGeminiResponseFormat(format *llm.ResponseFormat) (json.RawMessage, error) {
	if format == nil {
		return nil, nil
	}
	if len(format.JSONSchema) == 0 || !json.Valid(format.JSONSchema) {
		return nil, fmt.Errorf("Gemini structured output requires a valid JSON schema")
	}
	return json.Marshal(map[string]any{
		"text": map[string]any{
			"mimeType": "APPLICATION_JSON",
			"schema":   json.RawMessage(format.JSONSchema),
		},
	})
}
func StreamGenerateContentPath(model string) (string, error) {
	model = strings.TrimSpace(strings.TrimPrefix(model, "models/"))
	if model == "" {
		return "", fmt.Errorf("Gemini model must not be empty")
	}
	return "/v1beta/models/" + url.PathEscape(model) + ":streamGenerateContent", nil
}

type geminiDecodeBlock struct {
	index     int
	kind      string
	toolID    string
	toolName  string
	arguments string
}
type geminiStreamDecoder struct {
	emit       func(llm.StreamEvent) error
	started    bool
	stopped    bool
	sawTool    bool
	nextBlock  int
	active     *geminiDecodeBlock
	responseID string
	model      string
}

func DecodeGenerateContentStream(r io.Reader, emit func(llm.StreamEvent) error) error {
	decoder := &geminiStreamDecoder{emit: emit}
	if err := Decode(r, decoder.decodeEvent); err != nil {
		return err
	}
	if decoder.started && !decoder.stopped {
		return fmt.Errorf("Gemini stream ended without finishReason")
	}
	return nil
}
func (d *geminiStreamDecoder) decodeEvent(event llm.Event) error {
	if len(event.Data) == 0 || string(event.Data) == "[DONE]" {
		return nil
	}
	var chunk generateContentResponse
	if err := json.Unmarshal(event.Data, &chunk); err != nil {
		return fmt.Errorf("decode Gemini stream chunk: %w", err)
	}
	if !d.started {
		d.started = true
		d.responseID = chunk.ResponseID
		d.model = chunk.ModelVersion
		if err := d.emit(llm.StreamEvent{
			Type:       llm.StreamEventResponseStart,
			ResponseID: d.responseID,
			Model:      d.model,
		}); err != nil {
			return err
		}
	}
	if chunk.UsageMetadata != nil {
		usage := usageFromMetadata(chunk.UsageMetadata)
		if err := d.emit(llm.StreamEvent{Type: llm.StreamEventUsage, Usage: &usage}); err != nil {
			return err
		}
	}
	if len(chunk.Candidates) > 1 {
		return fmt.Errorf("Gemini stream chunk has %d candidates; translation requires exactly one", len(chunk.Candidates))
	}
	if len(chunk.Candidates) == 0 {
		return nil
	}
	candidate := chunk.Candidates[0]
	for _, part := range candidate.Content.Parts {
		if err := d.decodePart(part); err != nil {
			return err
		}
	}
	if candidate.FinishReason == "" {
		return nil
	}
	stop := decodeGeminiFinishReason(candidate.FinishReason, nil)
	if d.sawTool && stop == llm.StopReasonEndTurn {
		stop = llm.StopReasonToolUse
	}
	if stop == llm.StopReasonUnknown {
		return fmt.Errorf("unsupported Gemini finishReason %q", candidate.FinishReason)
	}
	if err := d.closeActive(); err != nil {
		return err
	}
	d.stopped = true
	return d.emit(llm.StreamEvent{Type: llm.StreamEventResponseStop, StopReason: stop})
}
func (d *geminiStreamDecoder) decodePart(part geminiPart) error {
	if part.Thought {
		if part.Text == nil || *part.Text == "" {
			return nil
		}
		if err := d.ensureReasoning(); err != nil {
			return err
		}
		return d.emit(llm.StreamEvent{Type: llm.StreamEventReasoningDelta, Index: d.active.index, ReasoningDelta: *part.Text})
	}
	if part.ThoughtSignature != "" && (part.Text == nil || *part.Text == "") && part.FunctionCall == nil && part.InlineData == nil && part.FileData == nil && part.FunctionResponse == nil {
		return nil
	}
	if part.Text != nil {
		if err := d.ensureText(); err != nil {
			return err
		}
		if *part.Text == "" {
			return nil
		}
		return d.emit(llm.StreamEvent{
			Type:      llm.StreamEventTextDelta,
			Index:     d.active.index,
			TextDelta: *part.Text,
		})
	}
	if part.FunctionCall != nil {
		return d.decodeFunctionCall(*part.FunctionCall)
	}
	if part.InlineData != nil || part.FileData != nil || part.FunctionResponse != nil {
		return fmt.Errorf("Gemini streamed output part cannot be represented by the current canonical stream")
	}
	return fmt.Errorf("Gemini stream contained an empty or unsupported part")
}
func (d *geminiStreamDecoder) ensureText() error {
	if d.active != nil && d.active.kind == "text" {
		return nil
	}
	if err := d.closeActive(); err != nil {
		return err
	}
	block := &geminiDecodeBlock{index: d.nextBlock, kind: "text"}
	d.nextBlock++
	d.active = block
	return d.emit(llm.StreamEvent{
		Type:  llm.StreamEventContentStart,
		Index: block.index,
		Block: llm.TextBlock{},
	})
}
func (d *geminiStreamDecoder) ensureReasoning() error {
	if d.active != nil && d.active.kind == "reasoning" {
		return nil
	}
	if err := d.closeActive(); err != nil {
		return err
	}
	block := &geminiDecodeBlock{index: d.nextBlock, kind: "reasoning"}
	d.nextBlock++
	d.active = block
	return d.emit(llm.StreamEvent{Type: llm.StreamEventContentStart, Index: block.index, Block: llm.ReasoningBlock{}})
}
func (d *geminiStreamDecoder) decodeFunctionCall(call geminiFunctionCall) error {
	id := call.ID
	if id == "" && d.active != nil && d.active.kind == "tool" && d.active.toolName == call.Name {
		id = d.active.toolID
	}
	if id == "" {
		id = fmt.Sprintf("gemini_call_%d", d.nextBlock)
	}
	if d.active == nil || d.active.kind != "tool" || d.active.toolID != id || d.active.toolName != call.Name {
		if err := d.closeActive(); err != nil {
			return err
		}
		block := &geminiDecodeBlock{index: d.nextBlock, kind: "tool", toolID: id, toolName: call.Name}
		d.nextBlock++
		d.active = block
		d.sawTool = true
		if err := d.emit(llm.StreamEvent{
			Type:  llm.StreamEventToolCallStart,
			Index: block.index,
			Block: llm.ToolCallBlock{ID: id, Name: call.Name, Arguments: json.RawMessage(`{}`)},
		}); err != nil {
			return err
		}
	}
	args := call.Args
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if !isJSONObject(args) {
		return fmt.Errorf("Gemini function call %q args must be a JSON object", call.Name)
	}
	encoded, err := compactJSON(args)
	if err != nil {
		return err
	}
	previous := d.active.arguments
	if encoded == previous {
		return nil
	}
	if previous != "" && !strings.HasPrefix(encoded, previous) {
		return fmt.Errorf("Gemini function call %q changed non-incrementally across stream chunks", call.Name)
	}
	delta := strings.TrimPrefix(encoded, previous)
	d.active.arguments = encoded
	if delta == "" {
		return nil
	}
	return d.emit(llm.StreamEvent{
		Type:  llm.StreamEventToolCallDelta,
		Index: d.active.index,
		ToolCallDelta: &llm.ToolCallDelta{
			ID:             id,
			Name:           call.Name,
			ArgumentsDelta: delta,
		},
	})
}
func (d *geminiStreamDecoder) closeActive() error {
	if d.active == nil {
		return nil
	}
	index := d.active.index
	d.active = nil
	return d.emit(llm.StreamEvent{Type: llm.StreamEventContentStop, Index: index})
}

type geminiEncodeBlock struct {
	index     int
	toolID    string
	toolName  string
	arguments strings.Builder
}
type GenerateContentStreamEncoder struct {
	w           io.Writer
	responseID  string
	model       string
	started     bool
	stopped     bool
	latestUsage llm.Usage
	tools       map[int]*geminiEncodeBlock
}

func NewGenerateContentStreamEncoder(w io.Writer) *GenerateContentStreamEncoder {
	return &GenerateContentStreamEncoder{w: w, tools: make(map[int]*geminiEncodeBlock)}
}
func (e *GenerateContentStreamEncoder) Encode(event llm.StreamEvent) error {
	switch event.Type {
	case llm.StreamEventResponseStart:
		if e.started {
			return fmt.Errorf("Gemini stream received duplicate response start")
		}
		e.started = true
		e.responseID = event.ResponseID
		e.model = event.Model
		return nil
	case llm.StreamEventContentStart:
		return nil
	case llm.StreamEventTextDelta:
		return e.writeChunk([]geminiPart{{Text: stringPointer(event.TextDelta)}}, "", nil)
	case llm.StreamEventToolCallStart:
		block, ok := event.Block.(llm.ToolCallBlock)
		if !ok {
			return fmt.Errorf("tool_call_start block is %T", event.Block)
		}
		e.tools[event.Index] = &geminiEncodeBlock{index: event.Index, toolID: block.ID, toolName: block.Name}
		return nil
	case llm.StreamEventToolCallDelta:
		state, ok := e.tools[event.Index]
		if !ok {
			return fmt.Errorf("tool_call_delta for unopened block %d", event.Index)
		}
		if event.ToolCallDelta == nil {
			return fmt.Errorf("tool_call_delta is missing delta payload")
		}
		state.arguments.WriteString(event.ToolCallDelta.ArgumentsDelta)
		return nil
	case llm.StreamEventContentStop:
		state, ok := e.tools[event.Index]
		if !ok {
			return nil
		}
		delete(e.tools, event.Index)
		arguments := state.arguments.String()
		if arguments == "" {
			arguments = "{}"
		}
		raw := json.RawMessage(arguments)
		if !isJSONObject(raw) {
			return fmt.Errorf("tool call %q streamed arguments are not a JSON object", state.toolName)
		}
		return e.writeChunk([]geminiPart{{FunctionCall: &geminiFunctionCall{
			ID: state.toolID, Name: state.toolName, Args: raw,
		}}}, "", nil)
	case llm.StreamEventUsage:
		if event.Usage != nil {
			e.latestUsage = *event.Usage
		}
		return nil
	case llm.StreamEventResponseStop:
		if len(e.tools) != 0 {
			indexes := make([]int, 0, len(e.tools))
			for index := range e.tools {
				indexes = append(indexes, index)
			}
			sort.Ints(indexes)
			return fmt.Errorf("Gemini stream stopped with open tool block %d", indexes[0])
		}
		finish, err := encodeGeminiFinishReason(event.StopReason)
		if err != nil {
			return err
		}
		e.stopped = true
		usage := usageMetadata(e.latestUsage)
		return e.writeChunk(nil, finish, usage)
	case llm.StreamEventReasoningDelta:
		text := event.ReasoningDelta
		if text == "" {
			return nil
		}
		return e.writeChunk([]geminiPart{{Text: &text, Thought: true}}, "", nil)
	case llm.StreamEventError:
		return fmt.Errorf("upstream stream errors cannot be represented as Gemini generateContent chunks")
	default:
		return fmt.Errorf("unsupported canonical stream event %q", event.Type)
	}
}
func (e *GenerateContentStreamEncoder) writeChunk(parts []geminiPart, finish string, usage *geminiUsageMetadata) error {
	chunk := generateContentResponse{
		Candidates: []geminiCandidate{{
			Content:      geminiContent{Role: "model", Parts: parts},
			FinishReason: finish,
		}},
		UsageMetadata: usage,
		ModelVersion:  e.model,
		ResponseID:    e.responseID,
	}
	return WriteJSON(e.w, "", chunk)
}
func stringPointer(value string) *string { return &value }
func GenerateContentPath(model string) (string, error) {
	model = strings.TrimSpace(strings.TrimPrefix(model, "models/"))
	if model == "" {
		return "", fmt.Errorf("Gemini model must not be empty")
	}
	return "/v1beta/models/" + url.PathEscape(model) + ":generateContent", nil
}
func DecodeGenerateContentRequest(data []byte) (llm.Request, error) {
	var wire generateContentRequest
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Request{}, fmt.Errorf("decode Gemini generateContent request: %w", err)
	}

	var topObject map[string]json.RawMessage
	if err := json.Unmarshal(data, &topObject); err != nil {
		return llm.Request{}, err
	}
	metadata, err := MetadataFromObject(topObject,
		[]string{"contents", "tools", "toolConfig", "systemInstruction", "generationConfig"},
		map[string][]string{
			"generationConfig": {"maxOutputTokens", "temperature", "topP", "stopSequences", "thinkingConfig", "responseFormat"},
			"toolConfig":       {"functionCallingConfig"},
		})
	if err != nil {
		return llm.Request{}, err
	}

	request := llm.Request{Metadata: metadata}
	if wire.GenerationConfig != nil {
		request.MaxOutputTokens = wire.GenerationConfig.MaxOutputTokens
		request.Temperature = wire.GenerationConfig.Temperature
		request.TopP = wire.GenerationConfig.TopP
		request.Stop = append([]string(nil), wire.GenerationConfig.StopSequences...)
		if wire.GenerationConfig.ThinkingConfig != nil {
			reasoning, err := decodeGeminiThinking(*wire.GenerationConfig.ThinkingConfig)
			if err != nil {
				return llm.Request{}, err
			}
			request.Reasoning = reasoning
		}
		if len(wire.GenerationConfig.ResponseFormat) != 0 {
			format, err := decodeGeminiResponseFormat(wire.GenerationConfig.ResponseFormat)
			if err != nil {
				return llm.Request{}, err
			}
			request.ResponseFormat = format
		}
	}
	if wire.SystemInstruction != nil {
		content, messageMetadata, err := decodeGeminiParts(wire.SystemInstruction.Parts, 0, nil)
		if err != nil {
			return llm.Request{}, fmt.Errorf("decode Gemini systemInstruction: %w", err)
		}
		request.Messages = append(request.Messages, llm.Message{Role: llm.RoleSystem, Content: content, Metadata: messageMetadata})
	}

	callNames := make(map[string]string)
	for i, content := range wire.Contents {
		role, err := decodeGeminiRole(content.Role)
		if err != nil {
			return llm.Request{}, fmt.Errorf("content %d: %w", i, err)
		}
		blocks, messageMetadata, err := decodeGeminiParts(content.Parts, i+1, callNames)
		if err != nil {
			return llm.Request{}, fmt.Errorf("content %d: %w", i, err)
		}
		request.Messages = append(request.Messages, llm.Message{Role: role, Content: blocks, Metadata: messageMetadata})
	}

	for _, tool := range wire.Tools {
		if len(tool.GoogleSearch) != 0 {
			request.Tools = append(request.Tools, llm.Tool{Kind: llm.ToolKindWebSearch})
		}
		for _, function := range tool.FunctionDeclarations {
			schema := function.Parameters
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object"}`)
			}
			request.Tools = append(request.Tools, llm.Tool{
				Kind:        llm.ToolKindFunction,
				Name:        function.Name,
				Description: function.Description,
				InputSchema: append(json.RawMessage(nil), schema...),
			})
		}
	}
	if wire.ToolConfig != nil && wire.ToolConfig.FunctionCallingConfig != nil {
		choice, err := decodeGeminiToolChoice(*wire.ToolConfig.FunctionCallingConfig)
		if err != nil {
			return llm.Request{}, err
		}
		request.ToolChoice = choice
	}
	if err := request.Validate(); err != nil {
		return llm.Request{}, fmt.Errorf("validate Gemini request: %w", err)
	}
	return request, nil
}
func EncodeGenerateContentRequest(request llm.Request) ([]byte, error) {
	if err := request.Validate(); err != nil {
		return nil, fmt.Errorf("validate canonical request: %w", err)
	}

	wire := generateContentRequest{}
	callNames := make(map[string]string)
	for _, message := range request.Messages {
		parts, err := encodeGeminiParts(message.Content, callNames)
		if err != nil {
			return nil, err
		}
		switch message.Role {
		case llm.RoleSystem:
			if wire.SystemInstruction == nil {
				wire.SystemInstruction = &geminiContent{}
			}
			wire.SystemInstruction.Parts = append(wire.SystemInstruction.Parts, parts...)
		case llm.RoleUser:
			wire.Contents = append(wire.Contents, geminiContent{Role: "user", Parts: parts})
		case llm.RoleAssistant:
			wire.Contents = append(wire.Contents, geminiContent{Role: "model", Parts: parts})
		default:
			return nil, fmt.Errorf("canonical role %q cannot be encoded as Gemini content", message.Role)
		}
	}
	if len(request.Tools) != 0 {
		functions := make([]geminiFunctionDeclaration, 0, len(request.Tools))
		for _, tool := range request.Tools {
			switch tool.Kind {
			case "", llm.ToolKindFunction:
				functions = append(functions, geminiFunctionDeclaration{
					Name:        tool.Name,
					Description: tool.Description,
					Parameters:  append(json.RawMessage(nil), tool.InputSchema...),
				})
			case llm.ToolKindWebSearch:
				wire.Tools = append(wire.Tools, geminiTool{GoogleSearch: json.RawMessage(`{}`)})
			default:
				return nil, fmt.Errorf("canonical tool kind %q cannot be encoded as Gemini tool", tool.Kind)
			}
		}
		if len(functions) != 0 {
			wire.Tools = append(wire.Tools, geminiTool{FunctionDeclarations: functions})
		}
	}
	if request.ToolChoice != nil {
		config, err := encodeGeminiToolChoice(*request.ToolChoice)
		if err != nil {
			return nil, err
		}
		wire.ToolConfig = &geminiToolConfig{FunctionCallingConfig: &config}
	}
	if request.MaxOutputTokens != nil || request.Temperature != nil || request.TopP != nil || len(request.Stop) != 0 || request.Reasoning != nil || request.ResponseFormat != nil {
		wire.GenerationConfig = &geminiGenerationConfig{
			MaxOutputTokens: request.MaxOutputTokens,
			Temperature:     request.Temperature,
			TopP:            request.TopP,
			StopSequences:   append([]string(nil), request.Stop...),
		}
		if request.Reasoning != nil {
			thinking, err := encodeGeminiThinking(*request.Reasoning)
			if err != nil {
				return nil, err
			}
			wire.GenerationConfig.ThinkingConfig = thinking
		}
		if request.ResponseFormat != nil {
			format, err := encodeGeminiResponseFormat(request.ResponseFormat)
			if err != nil {
				return nil, err
			}
			wire.GenerationConfig.ResponseFormat = format
		}
	}
	data, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode Gemini generateContent request: %w", err)
	}
	return data, nil
}
func decodeGeminiThinking(config geminiThinkingConfig) (*llm.ReasoningConfig, error) {
	reasoning := &llm.ReasoningConfig{Enabled: true}
	if config.IncludeThoughts != nil {
		if *config.IncludeThoughts {
			reasoning.Summary = "auto"
		} else {
			reasoning.Summary = "none"
		}
	}
	if config.ThinkingBudget != nil {
		reasoning.BudgetTokens = *config.ThinkingBudget
		switch *config.ThinkingBudget {
		case 0:
			reasoning.Enabled = false
		case -1:
			reasoning.Mode = "dynamic"
		}
	}
	if config.ThinkingLevel != "" {
		reasoning.Effort = strings.ToLower(config.ThinkingLevel)
	}
	return reasoning, nil
}
func encodeGeminiThinking(reasoning llm.ReasoningConfig) (*geminiThinkingConfig, error) {
	config := &geminiThinkingConfig{}
	switch reasoning.Summary {
	case "":
	case "none":
		value := false
		config.IncludeThoughts = &value
	case "auto", "concise", "detailed":
		value := true
		config.IncludeThoughts = &value
	default:
		return nil, fmt.Errorf("unsupported canonical reasoning summary %q for Gemini", reasoning.Summary)
	}

	switch {
	case reasoning.BudgetTokens != 0:
		if reasoning.BudgetTokens < -1 {
			return nil, fmt.Errorf("invalid Gemini thinking budget %d", reasoning.BudgetTokens)
		}
		budget := reasoning.BudgetTokens
		config.ThinkingBudget = &budget
	case reasoning.Mode == "dynamic":
		budget := -1
		config.ThinkingBudget = &budget
	case reasoning.Effort != "":
		switch reasoning.Effort {
		case "none":
			budget := 0
			config.ThinkingBudget = &budget
		case "minimal", "low", "medium", "high":
			config.ThinkingLevel = strings.ToUpper(reasoning.Effort)
		default:
			return nil, fmt.Errorf("unsupported Gemini thinking effort %q", reasoning.Effort)
		}
	case reasoning.Mode == "disabled":
		budget := 0
		config.ThinkingBudget = &budget
	}
	return config, nil
}

var geminiRoles = map[string]llm.Role{
	"":      llm.RoleUser,
	"user":  llm.RoleUser,
	"model": llm.RoleAssistant,
}

func decodeGeminiRole(role string) (llm.Role, error) {
	return DecodeRole(role, "Gemini", geminiRoles)
}
func decodeGeminiToolChoice(config geminiFunctionCallingConfig) (*llm.ToolChoice, error) {
	switch strings.ToUpper(config.Mode) {
	case "", "AUTO":
		return &llm.ToolChoice{Mode: llm.ToolChoiceAuto}, nil
	case "NONE":
		return &llm.ToolChoice{Mode: llm.ToolChoiceNone}, nil
	case "ANY":
		if len(config.AllowedFunctionNames) == 1 {
			return &llm.ToolChoice{Mode: llm.ToolChoiceNamed, Name: config.AllowedFunctionNames[0]}, nil
		}
		if len(config.AllowedFunctionNames) == 0 {
			return &llm.ToolChoice{Mode: llm.ToolChoiceRequired}, nil
		}
		return nil, fmt.Errorf("Gemini allowedFunctionNames with multiple names has no canonical tool-choice equivalent")
	default:
		return nil, fmt.Errorf("unsupported Gemini function calling mode %q", config.Mode)
	}
}
func encodeGeminiToolChoice(choice llm.ToolChoice) (geminiFunctionCallingConfig, error) {
	switch choice.Mode {
	case llm.ToolChoiceAuto:
		return geminiFunctionCallingConfig{Mode: "AUTO"}, nil
	case llm.ToolChoiceRequired:
		return geminiFunctionCallingConfig{Mode: "ANY"}, nil
	case llm.ToolChoiceNone:
		return geminiFunctionCallingConfig{Mode: "NONE"}, nil
	case llm.ToolChoiceNamed:
		return geminiFunctionCallingConfig{Mode: "ANY", AllowedFunctionNames: []string{choice.Name}}, nil
	default:
		return geminiFunctionCallingConfig{}, fmt.Errorf("unsupported canonical tool choice %q for Gemini", choice.Mode)
	}
}
