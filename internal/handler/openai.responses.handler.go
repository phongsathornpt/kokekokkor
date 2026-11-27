package handler

// openai.responses.handler.go — POST /v1/responses and the stored-state
// surface (/v1/responses/*, /v1/conversations*): request/response codecs,
// response-state assembly, and background response state encoding.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
)

// Gateway-hosted OpenAI state: stored responses
// (/v1/responses/*) and conversations (/v1/conversations*). Same-protocol
// upstream passthrough never reaches these helpers.
func (h *OpenAIHandler) serveStoredResponse(w http.ResponseWriter, r *http.Request) bool {
	manager, ok := h.translator.(StoredResponseManager)
	if !ok {
		return false
	}
	status, payload, handled, err := manager.HandleStoredResponse(r.Context(), r.Method, r.URL.Path)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true
	}
	if !handled {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(payload)
	return true
}
func (h *OpenAIHandler) serveConversation(w http.ResponseWriter, r *http.Request) bool {
	manager, ok := h.translator.(ConversationManager)
	if !ok {
		return false
	}
	body, err := ReplayBody(r)
	if err != nil {
		if errors.Is(err, ErrReplayBodyTooLarge) {
			writeOpenAIError(w, http.StatusRequestEntityTooLarge, "request_too_large", err.Error())
			return true
		}
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true
	}
	status, payload, handled, err := manager.HandleConversation(r.Context(), r.Method, r.URL.Path, body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return true
	}
	if !handled {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(payload)
	return true
}
func DecodeConversationItems(raw json.RawMessage) ([]llm.Message, error) {
	return decodeResponsesInput(raw)
}
func EncodeBackgroundResponseState(state dto.BackgroundResponseState) ([]byte, error) {
	if state.CreatedAt == 0 {
		state.CreatedAt = time.Now().Unix()
	}
	var conversation any
	if state.ConversationID != "" {
		conversation = responseConversation{ID: state.ConversationID}
	}
	var responseError any
	if state.ErrorMessage != "" {
		responseError = map[string]any{
			"code":    "background_error",
			"message": state.ErrorMessage,
		}
	}
	return json.Marshal(map[string]any{
		"id":                   NormalizeResponsesID(state.ID),
		"object":               "response",
		"created_at":           state.CreatedAt,
		"status":               state.Status,
		"error":                responseError,
		"incomplete_details":   nil,
		"model":                state.Model,
		"output":               []any{},
		"parallel_tool_calls":  true,
		"previous_response_id": nullableString(state.PreviousResponseID),
		"conversation":         conversation,
		"background":           true,
		"store":                state.Store,
		"usage":                nil,
		"metadata":             map[string]string{},
	})
}
func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}
func DecodeResponsesRequest(data []byte) (llm.Request, error) {
	var wire responsesRequest
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Request{}, fmt.Errorf("decode OpenAI Responses request: %w", err)
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return llm.Request{}, fmt.Errorf("decode OpenAI Responses metadata: %w", err)
	}
	rawTools := CloneRaw(raw["tools"])
	for _, key := range []string{
		"model", "instructions", "input", "tools", "tool_choice",
		"parallel_tool_calls", "max_output_tokens", "temperature", "top_p", "reasoning", "text",
		"previous_response_id", "conversation", "store", "background",
	} {
		delete(raw, key)
	}

	request := llm.Request{
		Model:           wire.Model,
		MaxOutputTokens: wire.MaxOutputTokens,
		Temperature:     wire.Temperature,
		TopP:            wire.TopP,
		Metadata:        raw,
	}
	state, err := decodeResponsesState(wire)
	if err != nil {
		return llm.Request{}, err
	}
	request.ResponseState = state
	if wire.Reasoning != nil {
		request.Reasoning = decodeResponsesReasoning(*wire.Reasoning)
	}
	if RawNonNull(wire.Text) {
		format, extras, err := decodeResponsesTextConfig(wire.Text)
		if err != nil {
			return llm.Request{}, err
		}
		request.ResponseFormat = format
		if len(extras) != 0 {
			if request.Metadata == nil {
				request.Metadata = make(map[string]json.RawMessage)
			}
			request.Metadata["openai.responses.text"] = extras
		}
	}

	if RawNonNull(wire.Instructions) {
		var instructions string
		if err := json.Unmarshal(wire.Instructions, &instructions); err != nil {
			return llm.Request{}, fmt.Errorf("Responses instructions must be a string: %w", err)
		}
		if instructions != "" {
			request.Messages = append(request.Messages, llm.Message{
				Role:    llm.RoleDeveloper,
				Content: []llm.ContentBlock{llm.TextBlock{Text: instructions}},
			})
			if request.ResponseState == nil {
				request.ResponseState = &llm.ResponseState{}
			}
			request.ResponseState.InstructionMessages = 1
		}
	}

	messages, err := decodeResponsesInput(wire.Input)
	if err != nil {
		return llm.Request{}, err
	}
	request.Messages = append(request.Messages, messages...)

	var rawToolObjects []map[string]json.RawMessage
	if RawNonNull(rawTools) {
		if err := json.Unmarshal(rawTools, &rawToolObjects); err != nil {
			return llm.Request{}, fmt.Errorf("decode Responses tool metadata: %w", err)
		}
	}
	for i, tool := range wire.Tools {
		switch tool.Type {
		case "function":
			if tool.Name == "" || len(tool.Parameters) == 0 {
				return llm.Request{}, fmt.Errorf("Responses function tool %d is missing name or parameters", i)
			}
			canonical := llm.Tool{
				Kind:        llm.ToolKindFunction,
				Name:        tool.Name,
				Description: tool.Description,
				InputSchema: CloneRaw(tool.Parameters),
			}
			if tool.Strict {
				canonical.Metadata = map[string]json.RawMessage{"openai.strict": json.RawMessage("true")}
			}
			request.Tools = append(request.Tools, canonical)
		case "web_search":
			if i >= len(rawToolObjects) {
				return llm.Request{}, fmt.Errorf("Responses web_search tool %d metadata is missing", i)
			}
			if extras := responseToolExtras(rawToolObjects[i], "type"); len(extras) != 0 {
				return llm.Request{}, fmt.Errorf("Responses web_search tool %d has unsupported options: %s", i, strings.Join(extras, ", "))
			}
			request.Tools = append(request.Tools, llm.Tool{Kind: llm.ToolKindWebSearch})
		default:
			return llm.Request{}, fmt.Errorf("Responses tool %d has unsupported type %q", i, tool.Type)
		}
	}

	if RawNonNull(wire.ToolChoice) {
		choice, err := decodeResponsesToolChoice(wire.ToolChoice)
		if err != nil {
			return llm.Request{}, err
		}
		request.ToolChoice = choice
	}
	if wire.ParallelToolCalls != nil && !*wire.ParallelToolCalls {
		if request.ToolChoice == nil {
			request.ToolChoice = &llm.ToolChoice{Mode: llm.ToolChoiceAuto}
		}
		request.ToolChoice.DisableParallel = true
	}

	if err := request.Validate(); err != nil {
		return llm.Request{}, fmt.Errorf("validate OpenAI Responses request: %w", err)
	}
	return request, nil
}
func decodeResponsesReasoning(wire responseReasoningConfig) *llm.ReasoningConfig {
	summary := wire.Summary
	if summary == "" {
		summary = wire.GenerateSummary
	}
	reasoning := &llm.ReasoningConfig{
		Enabled: wire.Effort != "none",
		Effort:  wire.Effort,
		Summary: summary,
	}
	if wire.Context != "" || wire.Mode != "" {
		reasoning.Metadata = make(map[string]json.RawMessage, 2)
		if wire.Context != "" {
			reasoning.Metadata["openai.context"], _ = json.Marshal(wire.Context)
		}
		if wire.Mode != "" {
			reasoning.Metadata["openai.mode"], _ = json.Marshal(wire.Mode)
		}
	}
	return reasoning
}
func ResponsesRequestStreams(data []byte) (bool, error) {
	stream, err := StreamFlag(data)
	if err != nil {
		return false, fmt.Errorf("decode Responses stream flag: %w", err)
	}
	return stream, nil
}
func decodeResponsesInput(raw json.RawMessage) ([]llm.Message, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, err
		}
		return []llm.Message{{
			Role:    llm.RoleUser,
			Content: []llm.ContentBlock{llm.TextBlock{Text: text}},
		}}, nil
	}
	if trimmed[0] != '[' {
		return nil, fmt.Errorf("Responses input must be a string or item array")
	}

	var items []responseInputItem
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, fmt.Errorf("decode Responses input items: %w", err)
	}
	messages := make([]llm.Message, 0, len(items))
	for i, item := range items {
		decoded, err := decodeResponseInputItem(item)
		if err != nil {
			return nil, fmt.Errorf("Responses input item %d: %w", i, err)
		}
		messages = append(messages, decoded...)
	}
	return messages, nil
}
func decodeResponseInputItem(item responseInputItem) ([]llm.Message, error) {
	switch item.Type {
	case "", "message":
		role, err := decodeResponsesRole(item.Role)
		if err != nil {
			return nil, err
		}
		content, err := decodeResponsesContent(item.Content)
		if err != nil {
			return nil, err
		}
		return []llm.Message{{Role: role, Content: content}}, nil

	case "function_call":
		arguments := json.RawMessage(item.Arguments)
		if len(arguments) == 0 {
			arguments = json.RawMessage(`{}`)
		}
		if !json.Valid(arguments) {
			return nil, fmt.Errorf("function_call arguments are not valid JSON")
		}
		return []llm.Message{{
			Role: llm.RoleAssistant,
			Content: []llm.ContentBlock{llm.ToolCallBlock{
				ID:        item.CallID,
				Name:      item.Name,
				Arguments: CloneRaw(arguments),
			}},
		}}, nil

	case "function_call_output":
		content, err := decodeFunctionCallOutput(item.Output)
		if err != nil {
			return nil, err
		}
		return []llm.Message{{
			Role: llm.RoleUser,
			Content: []llm.ContentBlock{llm.ToolResultBlock{
				ToolCallID: item.CallID,
				Content:    content,
			}},
		}}, nil

	default:
		return nil, fmt.Errorf("unsupported Responses input item type %q", item.Type)
	}
}
func decodeResponsesContent(raw json.RawMessage) ([]llm.ContentBlock, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, err
		}
		return []llm.ContentBlock{llm.TextBlock{Text: text}}, nil
	}

	var parts []responseContentPart
	if err := json.Unmarshal(trimmed, &parts); err != nil {
		return nil, fmt.Errorf("decode Responses message content: %w", err)
	}
	blocks := make([]llm.ContentBlock, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case "input_text", "output_text":
			blocks = append(blocks, llm.TextBlock{Text: part.Text})
		case "input_image":
			if part.FileID != "" {
				blocks = append(blocks, llm.ImageBlock{Source: llm.MediaSource{Type: llm.MediaSourceFile, FileID: part.FileID}})
				continue
			}
			if part.ImageURL == "" {
				return nil, fmt.Errorf("input_image requires image_url or file_id")
			}
			blocks = append(blocks, llm.ImageBlock{Source: decodeImageURL(part.ImageURL)})
		case "input_file":
			switch {
			case part.FileData != "":
				mediaType, data, ok := parseDataURL(part.FileData)
				if !ok {
					return nil, fmt.Errorf("input_file file_data must be a base64 data URL")
				}
				if _, err := base64.StdEncoding.DecodeString(data); err != nil {
					return nil, fmt.Errorf("input_file file_data contains invalid base64: %w", err)
				}
				blocks = append(blocks, llm.DocumentBlock{
					Source: llm.MediaSource{Type: llm.MediaSourceBase64, MediaType: mediaType, Data: data},
					Name:   part.Filename,
				})
			case part.FileID != "":
				blocks = append(blocks, llm.DocumentBlock{Source: llm.MediaSource{Type: llm.MediaSourceFile, FileID: part.FileID}, Name: part.Filename})
			case part.FileURL != "":
				blocks = append(blocks, llm.DocumentBlock{Source: llm.MediaSource{Type: llm.MediaSourceURL, URL: part.FileURL}, Name: part.Filename})
			default:
				return nil, fmt.Errorf("input_file requires file_data, file_id, or file_url")
			}
		default:
			return nil, fmt.Errorf("unsupported Responses content part %q", part.Type)
		}
	}
	return blocks, nil
}
func decodeFunctionCallOutput(raw json.RawMessage) ([]llm.ContentBlock, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return []llm.ContentBlock{llm.TextBlock{}}, nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, err
		}
		return []llm.ContentBlock{llm.TextBlock{Text: text}}, nil
	}
	return decodeResponsesContent(trimmed)
}

var responsesRoles = map[string]llm.Role{
	"system":    llm.RoleSystem,
	"developer": llm.RoleDeveloper,
	"user":      llm.RoleUser,
	"assistant": llm.RoleAssistant,
}

func decodeResponsesRole(role string) (llm.Role, error) {
	return DecodeRole(role, "Responses message", responsesRoles)
}
func decodeResponsesToolChoice(raw json.RawMessage) (*llm.ToolChoice, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var value string
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return nil, err
		}
		switch value {
		case "auto":
			return &llm.ToolChoice{Mode: llm.ToolChoiceAuto}, nil
		case "required":
			return &llm.ToolChoice{Mode: llm.ToolChoiceRequired}, nil
		case "none":
			return &llm.ToolChoice{Mode: llm.ToolChoiceNone}, nil
		default:
			return nil, fmt.Errorf("unsupported Responses tool_choice %q", value)
		}
	}

	var choice struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(trimmed, &choice); err != nil {
		return nil, fmt.Errorf("decode Responses tool_choice: %w", err)
	}
	if choice.Type != "function" || choice.Name == "" {
		return nil, fmt.Errorf("unsupported Responses tool_choice type %q", choice.Type)
	}
	return &llm.ToolChoice{Mode: llm.ToolChoiceNamed, Name: choice.Name}, nil
}
func responseToolExtras(object map[string]json.RawMessage, known ...string) []string {
	if len(object) == 0 {
		return nil
	}
	// Fast path for the only hot call site (known == ["type"]): skip the
	// per-tool map allocation and compare directly.
	if len(known) == 1 {
		single := known[0]
		extras := make([]string, 0, len(object))
		for key := range object {
			if key != single {
				extras = append(extras, key)
			}
		}
		sort.Strings(extras)
		if len(extras) == 0 {
			return nil
		}
		return extras
	}
	allowed := make(map[string]struct{}, len(known))
	for _, key := range known {
		allowed[key] = struct{}{}
	}
	extras := make([]string, 0, len(object))
	for key := range object {
		if _, ok := allowed[key]; !ok {
			extras = append(extras, key)
		}
	}
	sort.Strings(extras)
	if len(extras) == 0 {
		return nil
	}
	return extras
}
func decodeResponsesState(wire responsesRequest) (*llm.ResponseState, error) {
	state := &llm.ResponseState{PreviousResponseID: wire.PreviousResponseID, Store: true}
	if wire.Store != nil {
		state.Store = *wire.Store
	}
	if wire.Background != nil {
		state.Background = *wire.Background
	}
	if RawNonNull(wire.Conversation) {
		var id string
		if err := json.Unmarshal(wire.Conversation, &id); err != nil {
			var object struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(wire.Conversation, &object); err != nil || object.ID == "" {
				return nil, fmt.Errorf("Responses conversation must be a string or object with id")
			}
			id = object.ID
		}
		state.ConversationID = id
	}
	if state.PreviousResponseID != "" && state.ConversationID != "" {
		return nil, fmt.Errorf("Responses previous_response_id cannot be used with conversation")
	}
	if state.Background && wire.Stream {
		return nil, fmt.Errorf("Responses background mode cannot be combined with stream=true")
	}
	if state.Background && !state.Store {
		return nil, fmt.Errorf("Responses background mode requires store=true")
	}
	return state, nil
}
func EncodeResponsesResponse(response llm.Response) ([]byte, error) {
	status := "completed"
	var incomplete any
	switch response.StopReason {
	case llm.StopReasonEndTurn, llm.StopReasonStopSequence, llm.StopReasonToolUse, llm.StopReasonContentBlock:
	case llm.StopReasonMaxTokens:
		status = "incomplete"
		incomplete = map[string]string{"reason": "max_output_tokens"}
	default:
		return nil, fmt.Errorf("unsupported canonical stop reason %q for Responses", response.StopReason)
	}

	output, outputText, err := encodeResponsesOutput(response)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	if response.CreatedAt != 0 {
		now = response.CreatedAt
	}
	response.ID = NormalizeResponsesID(response.ID)
	var conversation *responseConversation
	if response.ConversationID != "" {
		conversation = &responseConversation{ID: response.ConversationID}
	}
	wire := responseObject{
		ID:                 response.ID,
		Object:             "response",
		CreatedAt:          now,
		Status:             status,
		Error:              nil,
		IncompleteDetails:  incomplete,
		Model:              response.Model,
		PreviousResponseID: response.PreviousResponseID,
		Conversation:       conversation,
		Background:         response.Background,
		Store:              response.Store,
		Output:             output,
		OutputText:         outputText,
		Usage:              encodeResponsesUsage(response.Usage),
	}
	if status == "completed" {
		wire.CompletedAt = now
	}

	encoded, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode OpenAI Responses response: %w", err)
	}
	return encoded, nil
}
func encodeResponsesUsage(usage llm.Usage) responseUsage {
	return responseUsage{
		InputTokens: usage.InputTokens,
		InputTokensDetails: responseInputTokenDetails{
			CachedTokens:     usage.CacheReadTokens,
			CacheWriteTokens: usage.CacheWriteTokens,
		},
		OutputTokens: usage.OutputTokens,
		OutputTokensDetail: responseOutputTokenDetails{
			ReasoningTokens: usage.ReasoningTokens,
		},
		TotalTokens: usage.InputTokens + usage.OutputTokens,
	}
}
func encodeResponsesOutput(response llm.Response) ([]responseOutputItem, string, error) {
	items := make([]responseOutputItem, 0, len(response.Content))
	var allText []string
	var textParts []responseOutputPart
	messageIndex := 0
	callIndex := 0
	searchIndex := 0
	reasoningIndex := 0
	isRefusal := response.StopReason == llm.StopReasonContentBlock

	flushText := func() {
		if len(textParts) == 0 {
			return
		}
		items = append(items, responseOutputItem{
			ID:      fmt.Sprintf("msg_gateway_%d", messageIndex),
			Type:    "message",
			Status:  "completed",
			Role:    "assistant",
			Content: append([]responseOutputPart(nil), textParts...),
		})
		messageIndex++
		textParts = textParts[:0]
	}

	for _, block := range response.Content {
		switch value := block.(type) {
		case llm.TextBlock:
			if isRefusal {
				textParts = append(textParts, responseOutputPart{
					Type:    "refusal",
					Refusal: value.Text,
				})
				continue
			}
			annotations := make([]any, 0, len(value.Citations))
			for _, citation := range value.Citations {
				annotations = append(annotations, responseURLCitation{
					Type:       "url_citation",
					StartIndex: citation.StartIndex,
					EndIndex:   citation.EndIndex,
					URL:        citation.URL,
					Title:      citation.Title,
				})
			}
			textParts = append(textParts, responseOutputPart{
				Type:        "output_text",
				Text:        value.Text,
				Annotations: annotations,
			})
			allText = append(allText, value.Text)

		case llm.WebSearchCallBlock:
			flushText()
			items = append(items, responseOutputItem{
				ID:     fmt.Sprintf("ws_gateway_%d", searchIndex),
				Type:   "web_search_call",
				Status: "completed",
				Action: &responseWebSearchAction{
					Type:    "search",
					Queries: append([]string(nil), value.Queries...),
				},
			})
			searchIndex++

		case llm.ToolCallBlock:
			flushText()
			items = append(items, responseOutputItem{
				ID:        fmt.Sprintf("fc_gateway_%d", callIndex),
				Type:      "function_call",
				Status:    "completed",
				CallID:    value.ID,
				Name:      value.Name,
				Arguments: string(value.Arguments),
			})
			callIndex++

		case llm.ReasoningBlock:
			flushText()
			if value.Text == "" {
				continue
			}
			items = append(items, responseOutputItem{
				ID:     fmt.Sprintf("rs_gateway_%d", reasoningIndex),
				Type:   "reasoning",
				Status: "completed",
				Summary: []responseSummaryPart{{
					Type: "summary_text",
					Text: value.Text,
				}},
			})
			reasoningIndex++

		default:
			return nil, "", fmt.Errorf("canonical response block %T cannot be represented in Responses output", block)
		}
	}
	flushText()
	return items, strings.Join(allText, ""), nil
}
func decodeResponsesTextConfig(raw json.RawMessage) (*llm.ResponseFormat, json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return nil, nil, fmt.Errorf("decode Responses text config: %w", err)
	}

	var responseFormat *llm.ResponseFormat
	if formatRaw, ok := object["format"]; ok {
		delete(object, "format")
		var format struct {
			Type        string          `json:"type"`
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Schema      json.RawMessage `json:"schema"`
			Strict      bool            `json:"strict"`
		}
		if err := json.Unmarshal(formatRaw, &format); err != nil {
			return nil, nil, fmt.Errorf("decode Responses text.format: %w", err)
		}
		switch format.Type {
		case "", "text":
		case "json_schema":
			responseFormat = &llm.ResponseFormat{
				Name:        format.Name,
				Description: format.Description,
				JSONSchema:  CloneRaw(format.Schema),
				Strict:      format.Strict,
			}
		default:
			object["format"] = CloneRaw(formatRaw)
		}
	}
	if len(object) == 0 {
		return responseFormat, nil, nil
	}
	extras, err := json.Marshal(object)
	if err != nil {
		return nil, nil, err
	}
	return responseFormat, extras, nil
}

type responsesRequest struct {
	Model              string                   `json:"model"`
	Instructions       json.RawMessage          `json:"instructions,omitempty"`
	Input              json.RawMessage          `json:"input,omitempty"`
	Tools              []responseTool           `json:"tools,omitempty"`
	ToolChoice         json.RawMessage          `json:"tool_choice,omitempty"`
	ParallelToolCalls  *bool                    `json:"parallel_tool_calls,omitempty"`
	MaxOutputTokens    *int                     `json:"max_output_tokens,omitempty"`
	Temperature        *float64                 `json:"temperature,omitempty"`
	TopP               *float64                 `json:"top_p,omitempty"`
	Reasoning          *responseReasoningConfig `json:"reasoning,omitempty"`
	Text               json.RawMessage          `json:"text,omitempty"`
	PreviousResponseID string                   `json:"previous_response_id,omitempty"`
	Conversation       json.RawMessage          `json:"conversation,omitempty"`
	Store              *bool                    `json:"store,omitempty"`
	Background         *bool                    `json:"background,omitempty"`
	Stream             bool                     `json:"stream,omitempty"`
}
type responseReasoningConfig struct {
	Context         string `json:"context,omitempty"`
	Effort          string `json:"effort,omitempty"`
	GenerateSummary string `json:"generate_summary,omitempty"`
	Mode            string `json:"mode,omitempty"`
	Summary         string `json:"summary,omitempty"`
}
type responseInputItem struct {
	Type      string          `json:"type,omitempty"`
	Role      string          `json:"role,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments string          `json:"arguments,omitempty"`
	Output    json.RawMessage `json:"output,omitempty"`
}
type responseContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
	FileID   string `json:"file_id,omitempty"`
	FileData string `json:"file_data,omitempty"`
	FileURL  string `json:"file_url,omitempty"`
	Filename string `json:"filename,omitempty"`
	Detail   string `json:"detail,omitempty"`
}
type responseTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      bool            `json:"strict,omitempty"`
}
type responseConversation struct {
	ID string `json:"id"`
}
type responseObject struct {
	ID                 string                `json:"id"`
	Object             string                `json:"object"`
	CreatedAt          int64                 `json:"created_at"`
	CompletedAt        int64                 `json:"completed_at,omitempty"`
	Status             string                `json:"status"`
	Error              any                   `json:"error"`
	IncompleteDetails  any                   `json:"incomplete_details"`
	Model              string                `json:"model"`
	PreviousResponseID string                `json:"previous_response_id,omitempty"`
	Conversation       *responseConversation `json:"conversation,omitempty"`
	Background         bool                  `json:"background"`
	Store              bool                  `json:"store"`
	Output             []responseOutputItem  `json:"output"`
	OutputText         string                `json:"output_text,omitempty"`
	Usage              responseUsage         `json:"usage"`
}
type responseWebSearchAction struct {
	Type    string   `json:"type"`
	Queries []string `json:"queries,omitempty"`
}
type responseOutputItem struct {
	ID        string                   `json:"id"`
	Type      string                   `json:"type"`
	Status    string                   `json:"status,omitempty"`
	Role      string                   `json:"role,omitempty"`
	Content   []responseOutputPart     `json:"content,omitempty"`
	Summary   []responseSummaryPart    `json:"summary,omitempty"`
	Action    *responseWebSearchAction `json:"action,omitempty"`
	CallID    string                   `json:"call_id,omitempty"`
	Name      string                   `json:"name,omitempty"`
	Arguments string                   `json:"arguments,omitempty"`
}
type responseSummaryPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}
type responseURLCitation struct {
	Type       string `json:"type"`
	StartIndex int    `json:"start_index"`
	EndIndex   int    `json:"end_index"`
	URL        string `json:"url"`
	Title      string `json:"title"`
}
type responseOutputPart struct {
	Type        string `json:"type"`
	Text        string `json:"text,omitempty"`
	Refusal     string `json:"refusal,omitempty"`
	Annotations []any  `json:"annotations,omitempty"`
}
type responseUsage struct {
	InputTokens        int64                      `json:"input_tokens"`
	InputTokensDetails responseInputTokenDetails  `json:"input_tokens_details"`
	OutputTokens       int64                      `json:"output_tokens"`
	OutputTokensDetail responseOutputTokenDetails `json:"output_tokens_details"`
	TotalTokens        int64                      `json:"total_tokens"`
}
type responseInputTokenDetails struct {
	CachedTokens     int64 `json:"cached_tokens,omitempty"`
	CacheWriteTokens int64 `json:"cache_write_tokens,omitempty"`
}
type responseOutputTokenDetails struct {
	ReasoningTokens int64 `json:"reasoning_tokens,omitempty"`
}
