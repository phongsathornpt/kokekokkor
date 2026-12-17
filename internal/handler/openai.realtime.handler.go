package handler

// openai.realtime.handler.go — OpenAI Realtime WebSocket surface: client
// event decode, server event encode, and the model-carrying request
// rewrite used before bridging to a cross-protocol upstream.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

// requestModel resolves query-carried models first, as used by the
// Realtime WebSocket endpoint, then inspects the top-level JSON
// model field while reconstructing the exact bytes consumed by
// the decoder plus the unread remainder. The forwarder therefore
// receives the original wire body.
func openaiRequestModel(r *http.Request) string {
	return PeekModel(r, "model")
}

type RealtimeCrossProtocolTranslator interface {
	ServeOpenAIRealtimeToGemini(http.ResponseWriter, *http.Request, provider.Target, string, string) error
}

func isRealtimeWebSocketRequest(r *http.Request) bool {
	if r == nil || r.Method != http.MethodGet || r.URL.Path != "/v1/realtime" {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return false
	}
	for _, token := range strings.Split(r.Header.Get("Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
			return true
		}
	}
	return false
}
func (h *OpenAIHandler) serveRealtimeWebSocket(w http.ResponseWriter, r *http.Request, plan provider.Plan, requestedModel string) {
	var lastErr error
	for i, attempt := range plan.Attempts {
		switch attempt.Target.EffectiveProtocol() {
		case provider.ProtocolOpenAI:
			attemptRequest := r
			if attempt.Model != requestedModel {
				attemptRequest = cloneWithQueryModel(r, attempt.Model)
			}
			allowFallback := i < len(plan.Attempts)-1
			if err := h.forwarder.ServeHTTPTo(w, attemptRequest, attempt.Target, allowFallback); err != nil {
				lastErr = err
				continue
			}
			return

		case provider.ProtocolGemini:
			if h.realtimeTranslator == nil {
				lastErr = errors.New("Realtime Gemini translator is not configured")
				continue
			}
			if err := h.realtimeTranslator.ServeOpenAIRealtimeToGemini(w, r, attempt.Target, requestedModel, attempt.Model); err != nil {
				lastErr = err
				continue
			}
			return

		default:
			lastErr = fmt.Errorf("Realtime WebSocket translation to %s is not implemented", attempt.Target.EffectiveProtocol())
		}
	}

	if lastErr == nil {
		lastErr = errors.New("all Realtime WebSocket upstream attempts were incompatible")
	}
	writeOpenAIError(w, http.StatusBadGateway, "upstream_error", lastErr.Error())
}
func cloneWithQueryModel(r *http.Request, model string) *http.Request {
	clone := r.Clone(r.Context())
	clone.Header = r.Header.Clone()
	urlCopy := *r.URL
	query := urlCopy.Query()
	query.Set("model", model)
	urlCopy.RawQuery = query.Encode()
	clone.URL = &urlCopy
	return clone
}

const openAIRealtimePCM16MediaType = "audio/pcm;rate=24000"

type realtimeEventEnvelope struct {
	Type     string          `json:"type"`
	EventID  string          `json:"event_id"`
	Session  json.RawMessage `json:"session"`
	Item     json.RawMessage `json:"item"`
	Audio    string          `json:"audio"`
	Response json.RawMessage `json:"response"`
}
type realtimeSessionWire struct {
	Model             string             `json:"model"`
	Instructions      string             `json:"instructions"`
	Modalities        []string           `json:"modalities"`
	OutputModalities  []string           `json:"output_modalities"`
	InputAudioFormat  string             `json:"input_audio_format"`
	OutputAudioFormat string             `json:"output_audio_format"`
	Tools             []realtimeToolWire `json:"tools"`
	ToolChoice        json.RawMessage    `json:"tool_choice"`
}
type realtimeToolWire struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}
type realtimeNamedToolChoiceWire struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}
type realtimeItemWire struct {
	Type    string            `json:"type"`
	Role    string            `json:"role"`
	Content []json.RawMessage `json:"content"`
	CallID  string            `json:"call_id"`
	Output  string            `json:"output"`
}
type realtimeTextPartWire struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func DecodeRealtimeEvent(data []byte) (llm.RealtimeEvent, error) {
	var wire realtimeEventEnvelope
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.RealtimeEvent{}, fmt.Errorf("decode OpenAI Realtime event: %w", err)
	}
	if wire.Type == "" {
		return llm.RealtimeEvent{}, fmt.Errorf("decode OpenAI Realtime event: missing type")
	}

	event := llm.RealtimeEvent{
		Type:     realtimeEventType(wire.Type),
		EventID:  wire.EventID,
		WireType: wire.Type,
		Session:  CloneRaw(wire.Session),
		Item:     CloneRaw(wire.Item),
		Audio:    wire.Audio,
		Response: CloneRaw(wire.Response),
	}
	if len(wire.Session) != 0 {
		session, err := decodeRealtimeSession(wire.Session)
		if err != nil {
			return llm.RealtimeEvent{}, err
		}
		event.SessionConfig = session
	}
	if len(wire.Item) != 0 {
		message, toolResult, err := decodeRealtimeItem(wire.Item)
		if err != nil {
			return llm.RealtimeEvent{}, err
		}
		event.Message = message
		event.ToolResult = toolResult
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return llm.RealtimeEvent{}, fmt.Errorf("decode OpenAI Realtime event fields: %w", err)
	}
	delete(fields, "type")
	delete(fields, "event_id")
	delete(fields, "session")
	delete(fields, "item")
	delete(fields, "audio")
	delete(fields, "response")
	if len(fields) != 0 {
		event.Metadata = fields
	}
	return event, nil
}
func decodeRealtimeSession(data json.RawMessage) (*llm.RealtimeSessionConfig, error) {
	var wire realtimeSessionWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, fmt.Errorf("decode OpenAI Realtime session: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, fmt.Errorf("decode OpenAI Realtime session fields: %w", err)
	}
	delete(fields, "model")
	delete(fields, "instructions")
	delete(fields, "modalities")
	delete(fields, "output_modalities")
	delete(fields, "input_audio_format")
	delete(fields, "output_audio_format")
	delete(fields, "tools")
	delete(fields, "tool_choice")

	modalities := append([]string(nil), wire.OutputModalities...)
	if len(modalities) == 0 {
		modalities = append(modalities, wire.Modalities...)
	}
	session := &llm.RealtimeSessionConfig{
		Model:            wire.Model,
		Instructions:     wire.Instructions,
		OutputModalities: modalities,
	}
	if wire.InputAudioFormat != "" {
		if wire.InputAudioFormat != "pcm16" {
			return nil, fmt.Errorf("decode OpenAI Realtime session: unsupported input_audio_format %q", wire.InputAudioFormat)
		}
		session.InputAudioMediaType = openAIRealtimePCM16MediaType
	}
	if wire.OutputAudioFormat != "" {
		if wire.OutputAudioFormat != "pcm16" {
			return nil, fmt.Errorf("decode OpenAI Realtime session: unsupported output_audio_format %q", wire.OutputAudioFormat)
		}
		session.OutputAudioMediaType = openAIRealtimePCM16MediaType
	}
	for _, tool := range wire.Tools {
		if tool.Type != "function" {
			return nil, fmt.Errorf("decode OpenAI Realtime session: unsupported tool type %q", tool.Type)
		}
		if tool.Name == "" || len(tool.Parameters) == 0 || !json.Valid(tool.Parameters) {
			return nil, fmt.Errorf("decode OpenAI Realtime session: invalid function tool")
		}
		session.Tools = append(session.Tools, llm.Tool{
			Name:        tool.Name,
			Description: tool.Description,
			InputSchema: CloneRaw(tool.Parameters),
		})
	}
	if RawNonNull(wire.ToolChoice) {
		choice, err := decodeRealtimeToolChoice(wire.ToolChoice)
		if err != nil {
			return nil, err
		}
		session.ToolChoice = choice
	}
	if len(fields) != 0 {
		session.Metadata = fields
	}
	return session, nil
}
func decodeRealtimeToolChoice(data json.RawMessage) (*llm.ToolChoice, error) {
	var mode string
	if err := json.Unmarshal(data, &mode); err == nil {
		switch mode {
		case "auto":
			return &llm.ToolChoice{Mode: llm.ToolChoiceAuto}, nil
		case "required":
			return &llm.ToolChoice{Mode: llm.ToolChoiceRequired}, nil
		case "none":
			return &llm.ToolChoice{Mode: llm.ToolChoiceNone}, nil
		default:
			return nil, fmt.Errorf("decode OpenAI Realtime tool_choice: unsupported mode %q", mode)
		}
	}

	var wire realtimeNamedToolChoiceWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, fmt.Errorf("decode OpenAI Realtime tool_choice: %w", err)
	}
	if wire.Type != "function" {
		return nil, fmt.Errorf("decode OpenAI Realtime tool_choice: unsupported type %q", wire.Type)
	}
	name := wire.Name
	if name == "" {
		name = wire.Function.Name
	}
	if name == "" {
		return nil, fmt.Errorf("decode OpenAI Realtime tool_choice: missing function name")
	}
	return &llm.ToolChoice{Mode: llm.ToolChoiceNamed, Name: name}, nil
}
func decodeRealtimeItem(data json.RawMessage) (*llm.Message, *llm.ToolResultBlock, error) {
	var wire realtimeItemWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, nil, fmt.Errorf("decode OpenAI Realtime item: %w", err)
	}
	if wire.Type == "function_call_output" {
		if wire.CallID == "" {
			return nil, nil, fmt.Errorf("decode OpenAI Realtime function_call_output: missing call_id")
		}
		return nil, &llm.ToolResultBlock{
			ToolCallID: wire.CallID,
			Content:    []llm.ContentBlock{llm.TextBlock{Text: wire.Output}},
		}, nil
	}
	if wire.Type != "message" {
		return nil, nil, nil
	}
	role := llm.Role(wire.Role)
	switch role {
	case llm.RoleSystem, llm.RoleDeveloper, llm.RoleUser, llm.RoleAssistant:
	default:
		return nil, nil, nil
	}

	message := &llm.Message{Role: role}
	for _, raw := range wire.Content {
		var part realtimeTextPartWire
		if err := json.Unmarshal(raw, &part); err != nil {
			return nil, nil, fmt.Errorf("decode OpenAI Realtime item content: %w", err)
		}
		switch part.Type {
		case "input_text", "text", "output_text":
			message.Content = append(message.Content, llm.TextBlock{Text: part.Text})
		default:
			return nil, nil, nil
		}
	}
	return message, nil, nil
}
func realtimeEventType(wireType string) llm.RealtimeEventType {
	switch wireType {
	case "session.start":
		return llm.RealtimeEventSessionStart
	case "session.update":
		return llm.RealtimeEventSessionUpdate
	case "input_audio_buffer.append", "input_audio.append":
		return llm.RealtimeEventInputAudioAppend
	case "input_audio_buffer.commit", "input_audio.commit":
		return llm.RealtimeEventInputAudioCommit
	case "input_audio_buffer.clear", "input_audio.clear":
		return llm.RealtimeEventInputAudioClear
	case "conversation.item.create", "response.item.create":
		return llm.RealtimeEventItemCreate
	case "response.create":
		return llm.RealtimeEventResponseCreate
	case "response.cancel":
		return llm.RealtimeEventResponseCancel
	default:
		return llm.RealtimeEventUnknown
	}
}

// RealtimeServerEncoder encodes the portable text/function/audio canonical
// stream into OpenAI Realtime WebSocket server events.
type RealtimeServerEncoder struct {
	sequence     uint64
	responseID   string
	model        string
	text         strings.Builder
	arguments    strings.Builder
	usage        llm.Usage
	started      bool
	contentOpen  bool
	stopped      bool
	activeKind   string
	activeIndex  int
	activeItemID string
	activeCallID string
	activeName   string
	output       []any
}

func NewRealtimeServerEncoder() *RealtimeServerEncoder { return &RealtimeServerEncoder{} }
func (e *RealtimeServerEncoder) Encode(event llm.StreamEvent) ([][]byte, error) {
	switch event.Type {
	case llm.StreamEventResponseStart:
		return e.startResponse(event)
	case llm.StreamEventContentStart, llm.StreamEventToolCallStart:
		return e.startContent(event)
	case llm.StreamEventTextDelta:
		return e.textDelta(event)
	case llm.StreamEventAudioDelta:
		return e.audioDelta(event)
	case llm.StreamEventToolCallDelta:
		return e.toolCallDelta(event)
	case llm.StreamEventUsage:
		if event.Usage != nil {
			e.usage = *event.Usage
		}
		return nil, nil
	case llm.StreamEventContentStop:
		return e.stopContent(event)
	case llm.StreamEventResponseStop:
		return e.stopResponse(event)
	default:
		return nil, fmt.Errorf("OpenAI Realtime server encoder: unsupported canonical event %q", event.Type)
	}
}
func (e *RealtimeServerEncoder) startResponse(event llm.StreamEvent) ([][]byte, error) {
	if e.started && !e.stopped {
		return nil, fmt.Errorf("OpenAI Realtime server encoder received duplicate response start")
	}
	e.reset()
	e.started = true
	e.model = event.Model
	e.responseID = event.ResponseID
	if e.responseID == "" {
		e.responseID = e.nextID("resp")
	}
	return e.marshalEvents(map[string]any{"type": "response.created", "event_id": e.nextID("event"), "response": e.responseSnapshot("in_progress", nil)})
}
func (e *RealtimeServerEncoder) startContent(event llm.StreamEvent) ([][]byte, error) {
	if !e.started || e.stopped || e.contentOpen {
		return nil, fmt.Errorf("content start outside valid OpenAI Realtime response state")
	}
	e.contentOpen = true
	e.activeIndex = event.Index
	e.activeItemID = e.nextID("item")
	outputIndex := len(e.output)

	switch block := event.Block.(type) {
	case llm.TextBlock:
		e.activeKind = "text"
		e.text.Reset()
		item := e.messageItemSnapshot("in_progress", map[string]any{"type": "text", "text": ""}, false)
		return e.marshalEvents(
			map[string]any{"type": "response.output_item.added", "event_id": e.nextID("event"), "response_id": e.responseID, "output_index": outputIndex, "item": item},
			map[string]any{"type": "response.content_part.added", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": outputIndex, "content_index": 0, "part": map[string]any{"type": "text", "text": ""}},
		)
	case llm.AudioBlock:
		if block.MediaType != "audio/pcm;rate=24000" {
			e.contentOpen = false
			return nil, fmt.Errorf("OpenAI Realtime audio bridge requires PCM 24kHz output, got %q", block.MediaType)
		}
		e.activeKind = "audio"
		part := map[string]any{"type": "audio", "transcript": ""}
		item := e.messageItemSnapshot("in_progress", part, false)
		return e.marshalEvents(
			map[string]any{"type": "response.output_item.added", "event_id": e.nextID("event"), "response_id": e.responseID, "output_index": outputIndex, "item": item},
			map[string]any{"type": "response.content_part.added", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": outputIndex, "content_index": 0, "part": part},
		)
	case llm.ToolCallBlock:
		if block.ID == "" || block.Name == "" {
			return nil, fmt.Errorf("OpenAI Realtime function call requires id and name")
		}
		e.activeKind = "tool"
		e.activeCallID = block.ID
		e.activeName = block.Name
		e.arguments.Reset()
		return e.marshalEvents(map[string]any{"type": "response.output_item.added", "event_id": e.nextID("event"), "response_id": e.responseID, "output_index": outputIndex, "item": e.toolItemSnapshot("in_progress", "")})
	default:
		e.contentOpen = false
		return nil, fmt.Errorf("OpenAI Realtime bridge cannot encode content block %T", event.Block)
	}
}
func (e *RealtimeServerEncoder) textDelta(event llm.StreamEvent) ([][]byte, error) {
	if !e.contentOpen || e.stopped || e.activeKind != "text" || event.Index != e.activeIndex {
		return nil, fmt.Errorf("text_delta outside active OpenAI Realtime text content")
	}
	e.text.WriteString(event.TextDelta)
	return e.marshalEvents(map[string]any{"type": "response.output_text.delta", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": len(e.output), "content_index": 0, "delta": event.TextDelta})
}
func (e *RealtimeServerEncoder) audioDelta(event llm.StreamEvent) ([][]byte, error) {
	if !e.contentOpen || e.stopped || e.activeKind != "audio" || event.Index != e.activeIndex {
		return nil, fmt.Errorf("audio_delta outside active OpenAI Realtime audio content")
	}
	if event.AudioMediaType != "" && event.AudioMediaType != "audio/pcm;rate=24000" {
		return nil, fmt.Errorf("OpenAI Realtime audio bridge cannot encode %q", event.AudioMediaType)
	}
	return e.marshalEvents(map[string]any{"type": "response.output_audio.delta", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": len(e.output), "content_index": 0, "delta": event.AudioDelta})
}
func (e *RealtimeServerEncoder) toolCallDelta(event llm.StreamEvent) ([][]byte, error) {
	if !e.contentOpen || e.stopped || e.activeKind != "tool" || event.Index != e.activeIndex {
		return nil, fmt.Errorf("tool_call_delta outside active OpenAI Realtime function call")
	}
	if event.ToolCallDelta == nil {
		return nil, fmt.Errorf("tool_call_delta is missing payload")
	}
	e.arguments.WriteString(event.ToolCallDelta.ArgumentsDelta)
	return e.marshalEvents(map[string]any{"type": "response.function_call_arguments.delta", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": len(e.output), "call_id": e.activeCallID, "delta": event.ToolCallDelta.ArgumentsDelta})
}
func (e *RealtimeServerEncoder) stopContent(event llm.StreamEvent) ([][]byte, error) {
	if !e.contentOpen || e.stopped || event.Index != e.activeIndex {
		return nil, fmt.Errorf("content_stop outside active OpenAI Realtime content")
	}
	e.contentOpen = false
	outputIndex := len(e.output)

	switch e.activeKind {
	case "text":
		text := e.text.String()
		part := map[string]any{"type": "text", "text": text}
		item := e.messageItemSnapshot("completed", part, true)
		e.output = append(e.output, item)
		return e.marshalEvents(
			map[string]any{"type": "response.output_text.done", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": outputIndex, "content_index": 0, "text": text},
			map[string]any{"type": "response.content_part.done", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": outputIndex, "content_index": 0, "part": part},
			map[string]any{"type": "response.output_item.done", "event_id": e.nextID("event"), "response_id": e.responseID, "output_index": outputIndex, "item": item},
		)
	case "audio":
		part := map[string]any{"type": "audio", "transcript": ""}
		item := e.messageItemSnapshot("completed", part, true)
		e.output = append(e.output, item)
		return e.marshalEvents(
			map[string]any{"type": "response.output_audio.done", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": outputIndex, "content_index": 0},
			map[string]any{"type": "response.content_part.done", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": outputIndex, "content_index": 0, "part": part},
			map[string]any{"type": "response.output_item.done", "event_id": e.nextID("event"), "response_id": e.responseID, "output_index": outputIndex, "item": item},
		)
	case "tool":
		arguments := e.arguments.String()
		if arguments == "" {
			arguments = "{}"
		}
		item := e.toolItemSnapshot("completed", arguments)
		e.output = append(e.output, item)
		return e.marshalEvents(
			map[string]any{"type": "response.function_call_arguments.done", "event_id": e.nextID("event"), "response_id": e.responseID, "item_id": e.activeItemID, "output_index": outputIndex, "call_id": e.activeCallID, "name": e.activeName, "arguments": arguments},
			map[string]any{"type": "response.output_item.done", "event_id": e.nextID("event"), "response_id": e.responseID, "output_index": outputIndex, "item": item},
		)
	default:
		return nil, fmt.Errorf("unknown OpenAI Realtime content kind %q", e.activeKind)
	}
}
func (e *RealtimeServerEncoder) stopResponse(event llm.StreamEvent) ([][]byte, error) {
	if !e.started || e.stopped || e.contentOpen {
		return nil, fmt.Errorf("response_stop outside valid OpenAI Realtime response state")
	}
	switch event.StopReason {
	case llm.StopReasonEndTurn, llm.StopReasonStopSequence, llm.StopReasonToolUse:
	default:
		return nil, fmt.Errorf("OpenAI Realtime bridge cannot encode stop reason %q", event.StopReason)
	}
	e.stopped = true
	return e.marshalEvents(map[string]any{"type": "response.done", "event_id": e.nextID("event"), "response": e.responseSnapshot("completed", nil)})
}
func (e *RealtimeServerEncoder) responseSnapshot(status string, statusDetails any) map[string]any {
	usage := any(nil)
	if e.usage.InputTokens != 0 || e.usage.OutputTokens != 0 || e.usage.CacheReadTokens != 0 || e.usage.ReasoningTokens != 0 {
		usage = map[string]any{"total_tokens": e.usage.InputTokens + e.usage.OutputTokens, "input_tokens": e.usage.InputTokens, "output_tokens": e.usage.OutputTokens, "input_token_details": map[string]any{"text_tokens": e.usage.InputTokens, "audio_tokens": 0, "image_tokens": 0, "cached_tokens": e.usage.CacheReadTokens}, "output_token_details": map[string]any{"text_tokens": e.usage.OutputTokens, "audio_tokens": 0}}
	}
	modality := "text"
	if e.activeKind == "audio" {
		modality = "audio"
	}
	return map[string]any{"object": "realtime.response", "id": e.responseID, "status": status, "status_details": statusDetails, "output": append([]any(nil), e.output...), "conversation_id": nil, "output_modalities": []string{modality}, "max_output_tokens": "inf", "usage": usage, "metadata": nil}
}
func (e *RealtimeServerEncoder) messageItemSnapshot(status string, part map[string]any, completed bool) map[string]any {
	content := []any{}
	if completed {
		content = append(content, part)
	}
	return map[string]any{"id": e.activeItemID, "object": "realtime.item", "type": "message", "status": status, "role": "assistant", "content": content}
}
func (e *RealtimeServerEncoder) toolItemSnapshot(status, arguments string) map[string]any {
	return map[string]any{"id": e.activeItemID, "object": "realtime.item", "type": "function_call", "status": status, "call_id": e.activeCallID, "name": e.activeName, "arguments": arguments}
}
func (e *RealtimeServerEncoder) marshalEvents(events ...map[string]any) ([][]byte, error) {
	encoded := make([][]byte, 0, len(events))
	for _, event := range events {
		data, err := json.Marshal(event)
		if err != nil {
			return nil, fmt.Errorf("encode OpenAI Realtime server event: %w", err)
		}
		encoded = append(encoded, data)
	}
	return encoded, nil
}
func (e *RealtimeServerEncoder) nextID(prefix string) string {
	e.sequence++
	return fmt.Sprintf("%s_gateway_%d", prefix, e.sequence)
}
func (e *RealtimeServerEncoder) reset() {
	e.responseID = ""
	e.model = ""
	e.text.Reset()
	e.arguments.Reset()
	e.usage = llm.Usage{}
	e.contentOpen = false
	e.stopped = false
	e.activeKind = ""
	e.activeIndex = 0
	e.activeItemID = ""
	e.activeCallID = ""
	e.activeName = ""
	e.output = nil
}
func EncodeRealtimeSessionCreated(model string) ([]byte, error) {
	return json.Marshal(map[string]any{
		"type":     "session.created",
		"event_id": "event_gateway_session_created",
		"session": map[string]any{
			"type":              "realtime",
			"object":            "realtime.session",
			"id":                "sess_gateway",
			"model":             model,
			"output_modalities": []string{"text"},
			"instructions":      "",
			"tools":             []any{},
			"tool_choice":       "auto",
			"max_output_tokens": "inf",
			"tracing":           nil,
			"truncation":        "auto",
			"prompt":            nil,
			"audio":             nil,
			"include":           nil,
		},
	})
}
func EncodeRealtimeError(code, message string) ([]byte, error) {
	if code == "" {
		code = "translation_error"
	}
	if message == "" {
		message = "realtime translation failed"
	}
	data, err := json.Marshal(map[string]any{
		"type":     "error",
		"event_id": "event_gateway_error",
		"error": map[string]any{
			"type":     code,
			"code":     code,
			"message":  message,
			"param":    nil,
			"event_id": nil,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("encode OpenAI Realtime error: %w", err)
	}
	return data, nil
}
