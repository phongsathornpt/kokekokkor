package handler

// openai.stream.handler.go — chat/completions and responses SSE codecs:
// stream decoders (upstream -> canonical events) and stream encoders
// (canonical events -> client frames).

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
)

type chatStreamChunk struct {
	ID      string               `json:"id"`
	Object  string               `json:"object,omitempty"`
	Model   string               `json:"model"`
	Choices []chatStreamChoice   `json:"choices"`
	Usage   *chatCompletionUsage `json:"usage,omitempty"`
}
type chatStreamChoice struct {
	Index        int             `json:"index"`
	Delta        chatStreamDelta `json:"delta"`
	FinishReason *string         `json:"finish_reason"`
}
type chatStreamDelta struct {
	Role             string               `json:"role,omitempty"`
	Content          *string              `json:"content,omitempty"`
	ReasoningContent *string              `json:"reasoning_content,omitempty"`
	Reasoning        *string              `json:"reasoning,omitempty"`
	ToolCalls        []chatStreamToolCall `json:"tool_calls,omitempty"`
}
type chatStreamToolCall struct {
	Index    int                    `json:"index"`
	ID       string                 `json:"id,omitempty"`
	Type     string                 `json:"type,omitempty"`
	Function chatStreamToolFunction `json:"function,omitempty"`
}
type chatStreamToolFunction struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

func ChatRequestStreams(data []byte) (bool, error) {
	stream, err := StreamFlag(data)
	if err != nil {
		return false, fmt.Errorf("decode OpenAI stream flag: %w", err)
	}
	return stream, nil
}
func DecodeChatStream(r io.Reader, emit func(llm.StreamEvent) error) error {
	started := false
	done := false
	stopSeen := false
	var pendingStop llm.StopReason
	textBlock := -1
	reasoningBlock := -1
	nextBlock := 0
	toolBlocks := make(map[int]int)
	openBlocks := make(map[int]struct{})

	err := Decode(r, func(event llm.Event) error {
		if string(event.Data) == "[DONE]" {
			done = true
			if pendingStop == "" || pendingStop == llm.StopReasonUnknown {
				return fmt.Errorf("OpenAI stream ended without a supported finish_reason")
			}
			if err := closeOpenBlocks(openBlocks, emit); err != nil {
				return err
			}
			stopSeen = true
			return emit(llm.StreamEvent{Type: llm.StreamEventResponseStop, StopReason: pendingStop})
		}
		if len(event.Data) == 0 {
			return nil
		}

		var chunk chatStreamChunk
		if err := json.Unmarshal(event.Data, &chunk); err != nil {
			return fmt.Errorf("decode OpenAI stream chunk: %w", err)
		}
		if !started {
			started = true
			if err := emit(llm.StreamEvent{
				Type:       llm.StreamEventResponseStart,
				ResponseID: chunk.ID,
				Model:      chunk.Model,
			}); err != nil {
				return err
			}
		}

		if chunk.Usage != nil {
			usage := usageFromCompletion(chunk.Usage)
			if err := emit(llm.StreamEvent{Type: llm.StreamEventUsage, Usage: &usage}); err != nil {
				return err
			}
		}

		for _, choice := range chunk.Choices {
			if choice.Index != 0 {
				return fmt.Errorf("OpenAI stream choice index %d is unsupported", choice.Index)
			}
			if reasoning := chatDeltaReasoning(choice.Delta); reasoning != "" {
				if reasoningBlock < 0 {
					reasoningBlock = nextBlock
					nextBlock++
					openBlocks[reasoningBlock] = struct{}{}
					if err := emit(llm.StreamEvent{
						Type:  llm.StreamEventContentStart,
						Index: reasoningBlock,
						Block: llm.ReasoningBlock{},
					}); err != nil {
						return err
					}
				}
				if err := emit(llm.StreamEvent{
					Type:           llm.StreamEventReasoningDelta,
					Index:          reasoningBlock,
					ReasoningDelta: reasoning,
				}); err != nil {
					return err
				}
			}
			if choice.Delta.Content != nil {
				if textBlock < 0 {
					textBlock = nextBlock
					nextBlock++
					openBlocks[textBlock] = struct{}{}
					if err := emit(llm.StreamEvent{
						Type:  llm.StreamEventContentStart,
						Index: textBlock,
						Block: llm.TextBlock{},
					}); err != nil {
						return err
					}
				}
				if *choice.Delta.Content != "" {
					if err := emit(llm.StreamEvent{
						Type:      llm.StreamEventTextDelta,
						Index:     textBlock,
						TextDelta: *choice.Delta.Content,
					}); err != nil {
						return err
					}
				}
			}

			for _, call := range choice.Delta.ToolCalls {
				blockIndex, exists := toolBlocks[call.Index]
				if !exists {
					blockIndex = nextBlock
					nextBlock++
					toolBlocks[call.Index] = blockIndex
					openBlocks[blockIndex] = struct{}{}
					arguments := json.RawMessage(`{}`)
					if err := emit(llm.StreamEvent{
						Type:  llm.StreamEventToolCallStart,
						Index: blockIndex,
						Block: llm.ToolCallBlock{
							ID:        call.ID,
							Name:      call.Function.Name,
							Arguments: arguments,
						},
					}); err != nil {
						return err
					}
				}
				if call.Function.Arguments != "" {
					if err := emit(llm.StreamEvent{
						Type:  llm.StreamEventToolCallDelta,
						Index: blockIndex,
						ToolCallDelta: &llm.ToolCallDelta{
							ArgumentsDelta: call.Function.Arguments,
						},
					}); err != nil {
						return err
					}
				}
			}

			if choice.FinishReason != nil {
				pendingStop = decodeChatFinishReason(*choice.FinishReason)
				if pendingStop == llm.StopReasonUnknown {
					return fmt.Errorf("unsupported OpenAI finish_reason %q", *choice.FinishReason)
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if started && !done && !stopSeen {
		return fmt.Errorf("OpenAI stream ended before [DONE]")
	}
	return nil
}
func chatDeltaReasoning(delta chatStreamDelta) string {
	if delta.ReasoningContent != nil {
		return *delta.ReasoningContent
	}
	if delta.Reasoning != nil {
		return *delta.Reasoning
	}
	return ""
}
func closeOpenBlocks(open map[int]struct{}, emit func(llm.StreamEvent) error) error {
	indexes := make([]int, 0, len(open))
	for index := range open {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	for _, index := range indexes {
		if err := emit(llm.StreamEvent{Type: llm.StreamEventContentStop, Index: index}); err != nil {
			return err
		}
		delete(open, index)
	}
	return nil
}

type ChatStreamEncoder struct {
	w            io.Writer
	includeUsage bool
	id           string
	model        string
	started      bool
	stopped      bool
	latestUsage  *llm.Usage
	toolIndexes  map[int]int
	nextTool     int
}

func NewChatStreamEncoder(w io.Writer, includeUsage bool) *ChatStreamEncoder {
	return &ChatStreamEncoder{
		w:            w,
		includeUsage: includeUsage,
		toolIndexes:  make(map[int]int),
	}
}
func (e *ChatStreamEncoder) Encode(event llm.StreamEvent) error {
	switch event.Type {
	case llm.StreamEventResponseStart:
		e.id = event.ResponseID
		e.model = event.Model
		e.started = true
		return e.writeChoice(chatStreamDelta{Role: "assistant"}, nil)

	case llm.StreamEventTextDelta:
		text := event.TextDelta
		return e.writeChoice(chatStreamDelta{Content: &text}, nil)

	case llm.StreamEventToolCallStart:
		block, ok := event.Block.(llm.ToolCallBlock)
		if !ok {
			return fmt.Errorf("tool_call_start block is %T", event.Block)
		}
		toolIndex, ok := e.toolIndexes[event.Index]
		if !ok {
			toolIndex = e.nextTool
			e.nextTool++
			e.toolIndexes[event.Index] = toolIndex
		}
		return e.writeChoice(chatStreamDelta{ToolCalls: []chatStreamToolCall{{
			Index: toolIndex,
			ID:    block.ID,
			Type:  "function",
			Function: chatStreamToolFunction{
				Name: block.Name,
			},
		}}}, nil)

	case llm.StreamEventToolCallDelta:
		if event.ToolCallDelta == nil {
			return fmt.Errorf("tool_call_delta is missing delta payload")
		}
		toolIndex, ok := e.toolIndexes[event.Index]
		if !ok {
			return fmt.Errorf("tool_call_delta for unopened block %d", event.Index)
		}
		return e.writeChoice(chatStreamDelta{ToolCalls: []chatStreamToolCall{{
			Index: toolIndex,
			Function: chatStreamToolFunction{
				Arguments: event.ToolCallDelta.ArgumentsDelta,
			},
		}}}, nil)

	case llm.StreamEventUsage:
		if event.Usage != nil {
			copy := *event.Usage
			e.latestUsage = &copy
		}
		return nil

	case llm.StreamEventResponseStop:
		finish, err := encodeChatFinishReason(event.StopReason)
		if err != nil {
			return err
		}
		if err := e.writeChoice(chatStreamDelta{}, &finish); err != nil {
			return err
		}
		if e.includeUsage && e.latestUsage != nil {
			if err := e.writeUsage(*e.latestUsage); err != nil {
				return err
			}
		}
		e.stopped = true
		return Write(e.w, llm.Event{Data: []byte("[DONE]")})

	case llm.StreamEventContentStart, llm.StreamEventContentStop:
		return nil
	case llm.StreamEventReasoningDelta:
		text := event.ReasoningDelta
		return e.writeChoice(chatStreamDelta{ReasoningContent: &text}, nil)
	case llm.StreamEventError:
		return fmt.Errorf("upstream stream error cannot be represented as a Chat Completions chunk")
	default:
		return fmt.Errorf("unsupported canonical stream event %q", event.Type)
	}
}
func (e *ChatStreamEncoder) writeChoice(delta chatStreamDelta, finish *string) error {
	chunk := chatStreamChunk{
		ID:     e.id,
		Object: "chat.completion.chunk",
		Model:  e.model,
		Choices: []chatStreamChoice{{
			Index:        0,
			Delta:        delta,
			FinishReason: finish,
		}},
	}
	return WriteJSON(e.w, "", chunk)
}
func (e *ChatStreamEncoder) writeUsage(usage llm.Usage) error {
	chunk := chatStreamChunk{
		ID:      e.id,
		Object:  "chat.completion.chunk",
		Model:   e.model,
		Choices: []chatStreamChoice{},
		Usage:   completionUsage(usage),
	}
	return WriteJSON(e.w, "", chunk)
}

type responsesStreamBlock struct {
	kind        string
	outputIndex int
	itemID      string
	callID      string
	name        string
	text        strings.Builder
	arguments   strings.Builder
}
type ResponsesStreamEncoder struct {
	w                  io.Writer
	includeObfuscation bool
	id                 string
	model              string
	createdAt          int64
	sequence           int64
	started            bool
	stopped            bool
	latestUsage        llm.Usage
	output             []responseOutputItem
	blocks             map[int]*responsesStreamBlock
	allText            strings.Builder
	refusalMode        bool
	previousResponseID string
	conversationID     string
	store              bool
}

func NewResponsesStreamEncoder(w io.Writer, includeObfuscation bool) *ResponsesStreamEncoder {
	return &ResponsesStreamEncoder{
		w:                  w,
		includeObfuscation: includeObfuscation,
		blocks:             make(map[int]*responsesStreamBlock),
	}
}
func (e *ResponsesStreamEncoder) SetRefusalMode(enabled bool) {
	e.refusalMode = enabled
}
func (e *ResponsesStreamEncoder) SetState(previousResponseID, conversationID string, store bool) {
	e.previousResponseID = previousResponseID
	e.conversationID = conversationID
	e.store = store
}
func (e *ResponsesStreamEncoder) Encode(event llm.StreamEvent) error {
	switch event.Type {
	case llm.StreamEventResponseStart:
		return e.startResponse(event)
	case llm.StreamEventContentStart:
		return e.startContent(event)
	case llm.StreamEventTextDelta:
		return e.writeTextDelta(event)
	case llm.StreamEventToolCallStart:
		return e.startToolCall(event)
	case llm.StreamEventToolCallDelta:
		return e.writeToolCallDelta(event)
	case llm.StreamEventContentStop:
		return e.stopContent(event)
	case llm.StreamEventUsage:
		if event.Usage != nil {
			e.latestUsage = *event.Usage
		}
		return nil
	case llm.StreamEventResponseStop:
		return e.stopResponse(event)
	case llm.StreamEventReasoningDelta:
		return e.writeReasoningDelta(event)
	case llm.StreamEventError:
		return e.failResponse(event)
	default:
		return fmt.Errorf("unsupported canonical stream event %q", event.Type)
	}
}
func (e *ResponsesStreamEncoder) startResponse(event llm.StreamEvent) error {
	if e.started {
		return fmt.Errorf("Responses stream received duplicate response start")
	}
	e.started = true
	e.id = NormalizeResponsesID(event.ResponseID)
	e.model = event.Model
	e.createdAt = time.Now().Unix()

	if err := e.write("response.created", map[string]any{
		"response": e.snapshot("in_progress", nil, false),
	}); err != nil {
		return err
	}
	return e.write("response.in_progress", map[string]any{
		"response": e.snapshot("in_progress", nil, false),
	})
}
func (e *ResponsesStreamEncoder) startContent(event llm.StreamEvent) error {
	if !e.started || e.stopped {
		return fmt.Errorf("content_start outside active Responses stream")
	}
	if _, exists := e.blocks[event.Index]; exists {
		return fmt.Errorf("content block %d already started", event.Index)
	}

	switch block := event.Block.(type) {
	case llm.ReasoningBlock:
		return e.startReasoningContent(event, block)
	case llm.TextBlock:
		state := &responsesStreamBlock{
			kind:        "text",
			outputIndex: len(e.output),
			itemID:      fmt.Sprintf("msg_gateway_%d", len(e.output)),
		}
		e.blocks[event.Index] = state
		item := responseOutputItem{
			ID:      state.itemID,
			Type:    "message",
			Status:  "in_progress",
			Role:    "assistant",
			Content: []responseOutputPart{},
		}
		e.output = append(e.output, item)
		if err := e.write("response.output_item.added", map[string]any{
			"output_index": state.outputIndex,
			"item":         item,
		}); err != nil {
			return err
		}
		part := responseOutputPart{Type: "output_text", Text: block.Text, Annotations: []any{}}
		if e.refusalMode {
			part = responseOutputPart{Type: "refusal", Refusal: block.Text}
		}
		if err := e.write("response.content_part.added", map[string]any{
			"item_id":       state.itemID,
			"output_index":  state.outputIndex,
			"content_index": 0,
			"part":          part,
		}); err != nil {
			return err
		}
		if block.Text != "" {
			state.text.WriteString(block.Text)
			if e.refusalMode {
				return e.writeRefusalDelta(state, block.Text)
			}
			e.allText.WriteString(block.Text)
			return e.writeOutputTextDelta(state, block.Text)
		}
		return nil
	default:
		return fmt.Errorf("content_start block %T is not supported by Responses stream encoder", event.Block)
	}
}
func (e *ResponsesStreamEncoder) writeTextDelta(event llm.StreamEvent) error {
	state, ok := e.blocks[event.Index]
	if !ok || state.kind != "text" {
		return fmt.Errorf("text_delta for unopened text block %d", event.Index)
	}
	state.text.WriteString(event.TextDelta)
	if e.refusalMode {
		return e.writeRefusalDelta(state, event.TextDelta)
	}
	e.allText.WriteString(event.TextDelta)
	return e.writeOutputTextDelta(state, event.TextDelta)
}
func (e *ResponsesStreamEncoder) startToolCall(event llm.StreamEvent) error {
	if !e.started || e.stopped {
		return fmt.Errorf("tool_call_start outside active Responses stream")
	}
	if _, exists := e.blocks[event.Index]; exists {
		return fmt.Errorf("content block %d already started", event.Index)
	}
	block, ok := event.Block.(llm.ToolCallBlock)
	if !ok {
		return fmt.Errorf("tool_call_start block is %T", event.Block)
	}
	state := &responsesStreamBlock{
		kind:        "tool",
		outputIndex: len(e.output),
		itemID:      fmt.Sprintf("fc_gateway_%d", len(e.output)),
		callID:      block.ID,
		name:        block.Name,
	}
	e.blocks[event.Index] = state
	item := responseOutputItem{
		ID:        state.itemID,
		Type:      "function_call",
		Status:    "in_progress",
		CallID:    state.callID,
		Name:      state.name,
		Arguments: "",
	}
	e.output = append(e.output, item)
	return e.write("response.output_item.added", map[string]any{
		"output_index": state.outputIndex,
		"item":         item,
	})
}
func (e *ResponsesStreamEncoder) writeToolCallDelta(event llm.StreamEvent) error {
	state, ok := e.blocks[event.Index]
	if !ok || state.kind != "tool" {
		return fmt.Errorf("tool_call_delta for unopened tool block %d", event.Index)
	}
	if event.ToolCallDelta == nil {
		return fmt.Errorf("tool_call_delta is missing delta payload")
	}
	if event.ToolCallDelta.ArgumentsDelta == "" {
		return nil
	}
	state.arguments.WriteString(event.ToolCallDelta.ArgumentsDelta)
	fields := map[string]any{
		"item_id":      state.itemID,
		"output_index": state.outputIndex,
		"delta":        event.ToolCallDelta.ArgumentsDelta,
	}
	e.addObfuscation(fields)
	return e.write("response.function_call_arguments.delta", fields)
}
func (e *ResponsesStreamEncoder) stopContent(event llm.StreamEvent) error {
	state, ok := e.blocks[event.Index]
	if !ok {
		return fmt.Errorf("content_stop for unopened block %d", event.Index)
	}
	delete(e.blocks, event.Index)

	switch state.kind {
	case "reasoning":
		return e.stopReasoningContent(state)
	case "text":
		text := state.text.String()
		if e.refusalMode {
			if err := e.write("response.refusal.done", map[string]any{
				"item_id":       state.itemID,
				"output_index":  state.outputIndex,
				"content_index": 0,
				"refusal":       text,
			}); err != nil {
				return err
			}
			part := responseOutputPart{Type: "refusal", Refusal: text}
			if err := e.write("response.content_part.done", map[string]any{
				"item_id":       state.itemID,
				"output_index":  state.outputIndex,
				"content_index": 0,
				"part":          part,
			}); err != nil {
				return err
			}
			e.output[state.outputIndex].Status = "completed"
			e.output[state.outputIndex].Content = []responseOutputPart{part}
			return e.write("response.output_item.done", map[string]any{
				"output_index": state.outputIndex,
				"item":         e.output[state.outputIndex],
			})
		}
		if err := e.write("response.output_text.done", map[string]any{
			"item_id":       state.itemID,
			"output_index":  state.outputIndex,
			"content_index": 0,
			"text":          text,
		}); err != nil {
			return err
		}
		part := responseOutputPart{Type: "output_text", Text: text, Annotations: []any{}}
		if err := e.write("response.content_part.done", map[string]any{
			"item_id":       state.itemID,
			"output_index":  state.outputIndex,
			"content_index": 0,
			"part":          part,
		}); err != nil {
			return err
		}
		e.output[state.outputIndex].Status = "completed"
		e.output[state.outputIndex].Content = []responseOutputPart{part}
		return e.write("response.output_item.done", map[string]any{
			"output_index": state.outputIndex,
			"item":         e.output[state.outputIndex],
		})

	case "tool":
		arguments := state.arguments.String()
		if arguments == "" {
			arguments = "{}"
		}
		if err := e.write("response.function_call_arguments.done", map[string]any{
			"item_id":      state.itemID,
			"output_index": state.outputIndex,
			"arguments":    arguments,
			"name":         state.name,
		}); err != nil {
			return err
		}
		e.output[state.outputIndex].Status = "completed"
		e.output[state.outputIndex].Arguments = arguments
		return e.write("response.output_item.done", map[string]any{
			"output_index": state.outputIndex,
			"item":         e.output[state.outputIndex],
		})
	default:
		return fmt.Errorf("unknown Responses stream block kind %q", state.kind)
	}
}
func (e *ResponsesStreamEncoder) stopResponse(event llm.StreamEvent) error {
	if !e.started || e.stopped {
		return fmt.Errorf("response_stop outside active Responses stream")
	}
	if len(e.blocks) != 0 {
		return fmt.Errorf("Responses stream stopped with %d open content blocks", len(e.blocks))
	}
	e.stopped = true

	switch event.StopReason {
	case llm.StopReasonEndTurn, llm.StopReasonStopSequence, llm.StopReasonToolUse:
		return e.write("response.completed", map[string]any{
			"response": e.snapshot("completed", nil, true),
		})
	case llm.StopReasonContentBlock:
		if !e.refusalMode {
			return fmt.Errorf("content-block stop requires refusal mode")
		}
		return e.write("response.completed", map[string]any{
			"response": e.snapshot("completed", nil, true),
		})
	case llm.StopReasonMaxTokens:
		return e.write("response.incomplete", map[string]any{
			"response": e.snapshot("incomplete", map[string]string{"reason": "max_output_tokens"}, false),
		})
	default:
		return fmt.Errorf("unsupported canonical stop reason %q for Responses stream", event.StopReason)
	}
}
func (e *ResponsesStreamEncoder) writeRefusalDelta(state *responsesStreamBlock, delta string) error {
	fields := map[string]any{
		"item_id":       state.itemID,
		"output_index":  state.outputIndex,
		"content_index": 0,
		"delta":         delta,
	}
	e.addObfuscation(fields)
	return e.write("response.refusal.delta", fields)
}
func (e *ResponsesStreamEncoder) writeOutputTextDelta(state *responsesStreamBlock, delta string) error {
	fields := map[string]any{
		"item_id":       state.itemID,
		"output_index":  state.outputIndex,
		"content_index": 0,
		"delta":         delta,
		"logprobs":      []any{},
	}
	e.addObfuscation(fields)
	return e.write("response.output_text.delta", fields)
}
func (e *ResponsesStreamEncoder) write(eventType string, fields map[string]any) error {
	fields["type"] = eventType
	fields["sequence_number"] = e.sequence
	e.sequence++
	return WriteJSON(e.w, eventType, fields)
}
func (e *ResponsesStreamEncoder) snapshot(status string, incomplete any, completed bool) responsesStreamSnapshot {
	var completedAt *int64
	if completed {
		now := time.Now().Unix()
		completedAt = &now
	}
	usage := encodeResponsesUsage(e.latestUsage)
	var previousResponseID any
	if e.previousResponseID != "" {
		previousResponseID = e.previousResponseID
	}
	var conversation *responseConversation
	if e.conversationID != "" {
		conversation = &responseConversation{ID: e.conversationID}
	}
	return responsesStreamSnapshot{
		ID:                 e.id,
		Object:             "response",
		CreatedAt:          e.createdAt,
		CompletedAt:        completedAt,
		Status:             status,
		Error:              nil,
		IncompleteDetails:  incomplete,
		Model:              e.model,
		Output:             append([]responseOutputItem(nil), e.output...),
		OutputText:         e.allText.String(),
		Usage:              &usage,
		ParallelToolCalls:  true,
		PreviousResponseID: previousResponseID,
		Conversation:       conversation,
		Reasoning:          map[string]any{"effort": nil, "summary": nil},
		Store:              e.store,
		Temperature:        1,
		Text:               map[string]any{"format": map[string]any{"type": "text"}},
		ToolChoice:         "auto",
		Tools:              []any{},
		TopP:               1,
		Truncation:         "disabled",
		Metadata:           map[string]string{},
	}
}
func (e *ResponsesStreamEncoder) addObfuscation(fields map[string]any) {
	if !e.includeObfuscation {
		return
	}
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return
	}
	fields["obfuscation"] = base64.RawURLEncoding.EncodeToString(raw[:])
}
func NormalizeResponsesID(upstreamID string) string {
	if strings.HasPrefix(upstreamID, "resp_") {
		return upstreamID
	}
	if upstreamID == "" {
		return "resp_gateway"
	}
	return "resp_" + upstreamID
}
func (e *ResponsesStreamEncoder) failResponse(event llm.StreamEvent) error {
	if !e.started || e.stopped {
		return fmt.Errorf("stream error outside active Responses stream")
	}
	if event.Error == nil {
		return fmt.Errorf("stream error is missing error payload")
	}

	e.stopped = true
	code := event.Error.Code
	if code == "" {
		code = "server_error"
	}
	snapshot := e.snapshot("failed", nil, false)
	snapshot.Error = map[string]any{
		"code":    code,
		"message": event.Error.Message,
	}
	return e.write("response.failed", map[string]any{
		"response": snapshot,
	})
}

type responsesStreamSnapshot struct {
	ID                 string                `json:"id"`
	Object             string                `json:"object"`
	CreatedAt          int64                 `json:"created_at"`
	CompletedAt        *int64                `json:"completed_at"`
	Status             string                `json:"status"`
	Error              any                   `json:"error"`
	IncompleteDetails  any                   `json:"incomplete_details"`
	Instructions       any                   `json:"instructions"`
	MaxOutputTokens    any                   `json:"max_output_tokens"`
	Model              string                `json:"model"`
	Output             []responseOutputItem  `json:"output"`
	OutputText         string                `json:"output_text,omitempty"`
	ParallelToolCalls  bool                  `json:"parallel_tool_calls"`
	PreviousResponseID any                   `json:"previous_response_id"`
	Conversation       *responseConversation `json:"conversation,omitempty"`
	Prompt             any                   `json:"prompt"`
	Reasoning          map[string]any        `json:"reasoning"`
	SafetyIdentifier   any                   `json:"safety_identifier"`
	ServiceTier        string                `json:"service_tier"`
	Store              bool                  `json:"store"`
	Temperature        float64               `json:"temperature"`
	Text               map[string]any        `json:"text"`
	ToolChoice         any                   `json:"tool_choice"`
	Tools              []any                 `json:"tools"`
	TopLogprobs        int                   `json:"top_logprobs"`
	TopP               float64               `json:"top_p"`
	Truncation         string                `json:"truncation"`
	Usage              *responseUsage        `json:"usage"`
	User               any                   `json:"user"`
	Metadata           map[string]string     `json:"metadata"`
}

func (e *ResponsesStreamEncoder) startReasoningContent(event llm.StreamEvent, block llm.ReasoningBlock) error {
	if block.Signature != "" || block.RedactedData != "" {
		return fmt.Errorf("reasoning block contains provider-only state")
	}
	state := &responsesStreamBlock{
		kind:        "reasoning",
		outputIndex: len(e.output),
		itemID:      fmt.Sprintf("rs_gateway_%d", len(e.output)),
	}
	e.blocks[event.Index] = state
	item := responseOutputItem{
		ID:      state.itemID,
		Type:    "reasoning",
		Status:  "in_progress",
		Summary: []responseSummaryPart{},
	}
	e.output = append(e.output, item)
	if err := e.write("response.output_item.added", map[string]any{
		"output_index": state.outputIndex,
		"item":         item,
	}); err != nil {
		return err
	}
	if err := e.write("response.reasoning_summary_part.added", map[string]any{
		"item_id":       state.itemID,
		"output_index":  state.outputIndex,
		"summary_index": 0,
		"part":          responseSummaryPart{Type: "summary_text", Text: ""},
	}); err != nil {
		return err
	}
	if block.Text == "" {
		return nil
	}
	state.text.WriteString(block.Text)
	return e.writeReasoningSummaryDelta(state, block.Text)
}
func (e *ResponsesStreamEncoder) writeReasoningDelta(event llm.StreamEvent) error {
	state, ok := e.blocks[event.Index]
	if !ok || state.kind != "reasoning" {
		return fmt.Errorf("reasoning_delta for unopened reasoning block %d", event.Index)
	}
	if event.ReasoningDelta == "" {
		return nil
	}
	state.text.WriteString(event.ReasoningDelta)
	return e.writeReasoningSummaryDelta(state, event.ReasoningDelta)
}
func (e *ResponsesStreamEncoder) stopReasoningContent(state *responsesStreamBlock) error {
	text := state.text.String()
	if err := e.write("response.reasoning_summary_text.done", map[string]any{
		"item_id":       state.itemID,
		"output_index":  state.outputIndex,
		"summary_index": 0,
		"text":          text,
	}); err != nil {
		return err
	}
	part := responseSummaryPart{Type: "summary_text", Text: text}
	if err := e.write("response.reasoning_summary_part.done", map[string]any{
		"item_id":       state.itemID,
		"output_index":  state.outputIndex,
		"summary_index": 0,
		"part":          part,
	}); err != nil {
		return err
	}
	e.output[state.outputIndex].Status = "completed"
	e.output[state.outputIndex].Summary = []responseSummaryPart{part}
	return e.write("response.output_item.done", map[string]any{
		"output_index": state.outputIndex,
		"item":         e.output[state.outputIndex],
	})
}
func (e *ResponsesStreamEncoder) writeReasoningSummaryDelta(state *responsesStreamBlock, delta string) error {
	fields := map[string]any{
		"item_id":       state.itemID,
		"output_index":  state.outputIndex,
		"summary_index": 0,
		"delta":         delta,
	}
	e.addObfuscation(fields)
	return e.write("response.reasoning_summary_text.delta", fields)
}
