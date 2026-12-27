package handler

// gemini.live.handler.go — Gemini Live (BidiGenerateContent) surface:
// server-message decode, client-message encode, the canonical-event
// decoder, and the WebSocket bridge used for OpenAI Realtime sessions.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

type LiveAudioChunk struct {
	MediaType string
	Data      string
}
type LiveServerContent struct {
	Text               []string
	Audio              []LiveAudioChunk
	GenerationComplete bool
	TurnComplete       bool
	Interrupted        bool
	Metadata           map[string]json.RawMessage
}
type LiveServerMessage struct {
	SetupComplete           bool
	ServerContent           *LiveServerContent
	Usage                   *llm.Usage
	ToolCall                json.RawMessage
	ToolCallCancellation    json.RawMessage
	GoAway                  json.RawMessage
	SessionResumptionUpdate json.RawMessage
	Metadata                map[string]json.RawMessage
}
type liveServerEnvelope struct {
	SetupComplete           json.RawMessage `json:"setupComplete"`
	ServerContent           json.RawMessage `json:"serverContent"`
	UsageMetadata           json.RawMessage `json:"usageMetadata"`
	ToolCall                json.RawMessage `json:"toolCall"`
	ToolCallCancellation    json.RawMessage `json:"toolCallCancellation"`
	GoAway                  json.RawMessage `json:"goAway"`
	SessionResumptionUpdate json.RawMessage `json:"sessionResumptionUpdate"`
}
type liveServerContentEnvelope struct {
	ModelTurn          liveContent `json:"modelTurn"`
	GenerationComplete bool        `json:"generationComplete"`
	TurnComplete       bool        `json:"turnComplete"`
	Interrupted        bool        `json:"interrupted"`
}
type liveContent struct {
	Parts []livePart `json:"parts"`
}
type livePart struct {
	Text       *string         `json:"text"`
	InlineData *liveInlineData `json:"inlineData"`
}
type liveInlineData struct {
	MediaType string `json:"mimeType"`
	Data      string `json:"data"`
}
type liveUsage struct {
	PromptTokenCount        int64 `json:"promptTokenCount"`
	ResponseTokenCount      int64 `json:"responseTokenCount"`
	ThoughtsTokenCount      int64 `json:"thoughtsTokenCount"`
	CachedContentTokenCount int64 `json:"cachedContentTokenCount"`
}

func DecodeLiveServerMessage(data []byte) (LiveServerMessage, error) {
	var wire liveServerEnvelope
	if err := json.Unmarshal(data, &wire); err != nil {
		return LiveServerMessage{}, fmt.Errorf("decode Gemini Live server message: %w", err)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return LiveServerMessage{}, fmt.Errorf("decode Gemini Live server message fields: %w", err)
	}

	message := LiveServerMessage{}
	messageTypeCount := 0
	if len(wire.SetupComplete) != 0 {
		message.SetupComplete = true
		messageTypeCount++
		delete(fields, "setupComplete")
	}
	if len(wire.ServerContent) != 0 {
		content, err := decodeLiveServerContent(wire.ServerContent)
		if err != nil {
			return LiveServerMessage{}, err
		}
		message.ServerContent = &content
		messageTypeCount++
		delete(fields, "serverContent")
	}
	if len(wire.ToolCall) != 0 {
		message.ToolCall = cloneRawMessage(wire.ToolCall)
		messageTypeCount++
		delete(fields, "toolCall")
	}
	if len(wire.ToolCallCancellation) != 0 {
		message.ToolCallCancellation = cloneRawMessage(wire.ToolCallCancellation)
		messageTypeCount++
		delete(fields, "toolCallCancellation")
	}
	if len(wire.GoAway) != 0 {
		message.GoAway = cloneRawMessage(wire.GoAway)
		messageTypeCount++
		delete(fields, "goAway")
	}
	if len(wire.SessionResumptionUpdate) != 0 {
		message.SessionResumptionUpdate = cloneRawMessage(wire.SessionResumptionUpdate)
		messageTypeCount++
		delete(fields, "sessionResumptionUpdate")
	}
	if messageTypeCount > 1 {
		return LiveServerMessage{}, fmt.Errorf("decode Gemini Live server message: multiple messageType fields")
	}

	if len(wire.UsageMetadata) != 0 {
		usage, err := decodeLiveUsage(wire.UsageMetadata)
		if err != nil {
			return LiveServerMessage{}, err
		}
		message.Usage = &usage
		delete(fields, "usageMetadata")
	}
	if len(fields) != 0 {
		message.Metadata = fields
	}
	return message, nil
}
func decodeLiveServerContent(data json.RawMessage) (LiveServerContent, error) {
	var wire liveServerContentEnvelope
	if err := json.Unmarshal(data, &wire); err != nil {
		return LiveServerContent{}, fmt.Errorf("decode Gemini Live server content: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return LiveServerContent{}, fmt.Errorf("decode Gemini Live server content fields: %w", err)
	}
	delete(fields, "modelTurn")
	delete(fields, "generationComplete")
	delete(fields, "turnComplete")
	delete(fields, "interrupted")

	content := LiveServerContent{
		GenerationComplete: wire.GenerationComplete,
		TurnComplete:       wire.TurnComplete,
		Interrupted:        wire.Interrupted,
	}
	for _, part := range wire.ModelTurn.Parts {
		if part.Text != nil {
			content.Text = append(content.Text, *part.Text)
		}
		if part.InlineData != nil {
			if part.InlineData.MediaType == "" || part.InlineData.Data == "" {
				return LiveServerContent{}, fmt.Errorf("decode Gemini Live inline data: missing mimeType or data")
			}
			content.Audio = append(content.Audio, LiveAudioChunk{
				MediaType: part.InlineData.MediaType,
				Data:      part.InlineData.Data,
			})
		}
	}
	if len(fields) != 0 {
		content.Metadata = fields
	}
	return content, nil
}
func decodeLiveUsage(data json.RawMessage) (llm.Usage, error) {
	var wire liveUsage
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Usage{}, fmt.Errorf("decode Gemini Live usage: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return llm.Usage{}, fmt.Errorf("decode Gemini Live usage fields: %w", err)
	}
	delete(fields, "promptTokenCount")
	delete(fields, "responseTokenCount")
	delete(fields, "thoughtsTokenCount")
	delete(fields, "cachedContentTokenCount")
	usage := llm.Usage{
		InputTokens:     wire.PromptTokenCount,
		OutputTokens:    wire.ResponseTokenCount,
		ReasoningTokens: wire.ThoughtsTokenCount,
		CacheReadTokens: wire.CachedContentTokenCount,
	}
	if len(fields) != 0 {
		usage.Metadata = fields
	}
	return usage, nil
}
func cloneRawMessage(value json.RawMessage) json.RawMessage {
	if len(value) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), value...)
}

const defaultRealtimeInputAudioMediaType = "audio/pcm;rate=24000"

// LiveClientEncoder converts the canonical text/function/audio realtime subset
// into Gemini Live client messages while enforcing session ordering rules.
type LiveClientEncoder struct {
	model               string
	inputAudioMediaType string
	setupSent           bool
	contentSent         bool
}

func NewLiveClientEncoder(model string) *LiveClientEncoder {
	return &LiveClientEncoder{model: model}
}
func (e *LiveClientEncoder) Encode(event llm.RealtimeEvent) ([]byte, error) {
	switch event.Type {
	case llm.RealtimeEventSessionStart, llm.RealtimeEventSessionUpdate:
		return e.encodeSetup(event)
	case llm.RealtimeEventItemCreate:
		if event.ToolResult != nil {
			return e.encodeToolResult(event.ToolResult)
		}
		return e.encodeMessage(event)
	case llm.RealtimeEventInputAudioAppend:
		return e.encodeAudioAppend(event.Audio)
	case llm.RealtimeEventInputAudioCommit:
		return e.encodeAudioCommit()
	case llm.RealtimeEventResponseCreate:
		return e.encodeTurnComplete()
	default:
		return nil, fmt.Errorf("Gemini Live client encoder: unsupported realtime event %q", event.Type)
	}
}
func (e *LiveClientEncoder) encodeSetup(event llm.RealtimeEvent) ([]byte, error) {
	if e.setupSent || e.contentSent {
		return nil, errLiveSetupAlready
	}
	if event.SessionConfig == nil {
		return nil, errors.New("Gemini Live setup requires canonical session configuration")
	}
	config := event.SessionConfig
	if len(config.Metadata) != 0 {
		return nil, errors.New("Gemini Live setup cannot encode provider-specific session metadata")
	}
	if len(config.OutputModalities) != 1 || (config.OutputModalities[0] != "text" && config.OutputModalities[0] != "audio") {
		return nil, errors.New("Gemini Live encoder requires exactly one text or audio output modality")
	}

	model := strings.TrimSpace(e.model)
	if model == "" {
		model = strings.TrimSpace(config.Model)
	}
	if model == "" {
		return nil, errors.New("Gemini Live setup requires a model")
	}
	if !strings.HasPrefix(model, "models/") {
		model = "models/" + model
	}

	modality := "TEXT"
	if config.OutputModalities[0] == "audio" {
		modality = "AUDIO"
	}
	setup := map[string]any{
		"model":              model,
		"responseModalities": []string{modality},
	}
	if config.Instructions != "" {
		setup["systemInstruction"] = map[string]any{
			"parts": []map[string]string{{"text": config.Instructions}},
		}
	}
	if len(config.Tools) != 0 {
		declarations := make([]map[string]any, 0, len(config.Tools))
		for _, tool := range config.Tools {
			if tool.Name == "" || len(tool.InputSchema) == 0 || !json.Valid(tool.InputSchema) {
				return nil, errors.New("Gemini Live function tool requires a name and valid JSON schema")
			}
			declaration := map[string]any{
				"name":       tool.Name,
				"parameters": json.RawMessage(tool.InputSchema),
			}
			if tool.Description != "" {
				declaration["description"] = tool.Description
			}
			declarations = append(declarations, declaration)
		}
		setup["tools"] = []map[string]any{{"functionDeclarations": declarations}}
	}
	if config.ToolChoice != nil {
		functionConfig := map[string]any{}
		switch config.ToolChoice.Mode {
		case llm.ToolChoiceAuto:
			functionConfig["mode"] = "AUTO"
		case llm.ToolChoiceRequired:
			functionConfig["mode"] = "ANY"
		case llm.ToolChoiceNone:
			functionConfig["mode"] = "NONE"
		case llm.ToolChoiceNamed:
			functionConfig["mode"] = "ANY"
			functionConfig["allowedFunctionNames"] = []string{config.ToolChoice.Name}
		default:
			return nil, fmt.Errorf("Gemini Live setup: unsupported tool choice %q", config.ToolChoice.Mode)
		}
		setup["toolConfig"] = map[string]any{"functionCallingConfig": functionConfig}
	}

	payload, err := json.Marshal(map[string]any{"setup": setup})
	if err != nil {
		return nil, fmt.Errorf("encode Gemini Live setup: %w", err)
	}
	e.inputAudioMediaType = config.InputAudioMediaType
	if e.inputAudioMediaType == "" {
		e.inputAudioMediaType = defaultRealtimeInputAudioMediaType
	}
	e.setupSent = true
	return payload, nil
}
func (e *LiveClientEncoder) encodeMessage(event llm.RealtimeEvent) ([]byte, error) {
	if !e.setupSent {
		return nil, errLiveSetupRequired
	}
	if event.Message == nil {
		return nil, errors.New("Gemini Live client content requires a canonical message")
	}
	if len(event.Message.Metadata) != 0 {
		return nil, errors.New("Gemini Live client content cannot encode provider-specific message metadata")
	}

	role := ""
	switch event.Message.Role {
	case llm.RoleUser:
		role = "user"
	case llm.RoleAssistant:
		role = "model"
	default:
		return nil, fmt.Errorf("Gemini Live client content: unsupported role %q", event.Message.Role)
	}

	parts := make([]map[string]string, 0, len(event.Message.Content))
	for _, block := range event.Message.Content {
		text, ok := block.(llm.TextBlock)
		if !ok {
			return nil, fmt.Errorf("Gemini Live client content: unsupported content block %T", block)
		}
		parts = append(parts, map[string]string{"text": text.Text})
	}
	if len(parts) == 0 {
		return nil, errors.New("Gemini Live client content requires at least one text part")
	}

	payload, err := json.Marshal(map[string]any{
		"clientContent": map[string]any{
			"turns":        []map[string]any{{"role": role, "parts": parts}},
			"turnComplete": false,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("encode Gemini Live client content: %w", err)
	}
	e.contentSent = true
	return payload, nil
}
func (e *LiveClientEncoder) encodeAudioAppend(audio string) ([]byte, error) {
	if !e.setupSent {
		return nil, errLiveSetupRequired
	}
	if audio == "" {
		return nil, errors.New("Gemini Live audio input is empty")
	}
	payload, err := json.Marshal(map[string]any{
		"realtimeInput": map[string]any{
			"audio": map[string]any{
				"data":     audio,
				"mimeType": e.inputAudioMediaType,
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("encode Gemini Live audio input: %w", err)
	}
	e.contentSent = true
	return payload, nil
}
func (e *LiveClientEncoder) encodeAudioCommit() ([]byte, error) {
	if !e.setupSent {
		return nil, errLiveSetupRequired
	}
	payload, err := json.Marshal(map[string]any{
		"realtimeInput": map[string]any{"audioStreamEnd": true},
	})
	if err != nil {
		return nil, fmt.Errorf("encode Gemini Live audio stream end: %w", err)
	}
	return payload, nil
}
func (e *LiveClientEncoder) encodeToolResult(result *llm.ToolResultBlock) ([]byte, error) {
	if !e.setupSent {
		return nil, errLiveSetupRequired
	}
	if result == nil || result.ToolCallID == "" || result.Name == "" {
		return nil, errors.New("Gemini Live tool response requires call id and function name")
	}
	if len(result.Content) != 1 {
		return nil, errors.New("Gemini Live tool response requires one text result")
	}
	text, ok := result.Content[0].(llm.TextBlock)
	if !ok {
		return nil, fmt.Errorf("Gemini Live tool response: unsupported content block %T", result.Content[0])
	}

	response := map[string]any{"output": text.Text}
	var decoded any
	if json.Unmarshal([]byte(text.Text), &decoded) == nil {
		if object, ok := decoded.(map[string]any); ok {
			response = object
		} else {
			response = map[string]any{"output": decoded}
		}
	}
	if result.IsError {
		response = map[string]any{"error": text.Text}
	}

	payload, err := json.Marshal(map[string]any{
		"toolResponse": map[string]any{
			"functionResponses": []map[string]any{{
				"id": result.ToolCallID, "name": result.Name, "response": response,
			}},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("encode Gemini Live tool response: %w", err)
	}
	e.contentSent = true
	return payload, nil
}
func (e *LiveClientEncoder) encodeTurnComplete() ([]byte, error) {
	if !e.setupSent {
		return nil, errLiveSetupRequired
	}
	payload, err := json.Marshal(map[string]any{
		"clientContent": map[string]any{"turnComplete": true},
	})
	if err != nil {
		return nil, fmt.Errorf("encode Gemini Live turn completion: %w", err)
	}
	e.contentSent = true
	return payload, nil
}

const geminiLiveOutputAudioMediaType = "audio/pcm;rate=24000"

// LiveStreamDecoder converts the portable text/function/audio subset of Gemini
// Live server messages into canonical stream events.
type LiveStreamDecoder struct {
	model        string
	responseOpen bool
	contentOpen  bool
	contentKind  string
}
type liveToolCallEnvelope struct {
	FunctionCalls []struct {
		ID   string          `json:"id"`
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"functionCalls"`
}

func NewLiveStreamDecoder(model string) *LiveStreamDecoder {
	return &LiveStreamDecoder{model: model}
}
func (d *LiveStreamDecoder) Decode(message LiveServerMessage) ([]llm.StreamEvent, error) {
	if len(message.Metadata) != 0 {
		return nil, errors.New("Gemini Live server message contains provider-specific metadata")
	}
	if len(message.ToolCallCancellation) != 0 {
		return nil, errors.New("Gemini Live tool-call cancellation has no portable OpenAI Realtime mapping")
	}
	if len(message.GoAway) != 0 || len(message.SessionResumptionUpdate) != 0 || message.SetupComplete {
		if message.ServerContent == nil && message.Usage == nil && len(message.ToolCall) == 0 {
			return nil, nil
		}
	}
	if message.ServerContent != nil && len(message.ServerContent.Metadata) != 0 {
		return nil, errors.New("Gemini Live server content contains provider-specific metadata")
	}
	if message.Usage != nil && len(message.Usage.Metadata) != 0 {
		return nil, errors.New("Gemini Live usage contains provider-specific metadata")
	}

	var events []llm.StreamEvent
	content := message.ServerContent
	if content != nil && len(content.Text) != 0 && len(content.Audio) != 0 {
		return nil, errors.New("Gemini Live mixed text/audio output is not portable to OpenAI Realtime")
	}
	if content != nil && (len(content.Text) != 0 || len(content.Audio) != 0 || content.GenerationComplete || content.TurnComplete || content.Interrupted) {
		if !d.responseOpen {
			events = append(events, llm.StreamEvent{Type: llm.StreamEventResponseStart, Model: d.model})
			d.responseOpen = true
		}
		if len(content.Text) != 0 {
			if d.contentOpen && d.contentKind != "text" {
				return nil, errors.New("Gemini Live changed output modality mid-content")
			}
			if !d.contentOpen {
				events = append(events, llm.StreamEvent{Type: llm.StreamEventContentStart, Index: 0, Block: llm.TextBlock{}})
				d.contentOpen = true
				d.contentKind = "text"
			}
			for _, text := range content.Text {
				events = append(events, llm.StreamEvent{Type: llm.StreamEventTextDelta, Index: 0, TextDelta: text})
			}
		}
		if len(content.Audio) != 0 {
			if d.contentOpen && d.contentKind != "audio" {
				return nil, errors.New("Gemini Live changed output modality mid-content")
			}
			if !d.contentOpen {
				events = append(events, llm.StreamEvent{Type: llm.StreamEventContentStart, Index: 0, Block: llm.AudioBlock{MediaType: geminiLiveOutputAudioMediaType}})
				d.contentOpen = true
				d.contentKind = "audio"
			}
			for _, audio := range content.Audio {
				if audio.MediaType != geminiLiveOutputAudioMediaType {
					return nil, fmt.Errorf("Gemini Live audio output has unsupported MIME type %q", audio.MediaType)
				}
				if _, err := base64.StdEncoding.DecodeString(audio.Data); err != nil {
					return nil, fmt.Errorf("Gemini Live audio output is not valid base64: %w", err)
				}
				events = append(events, llm.StreamEvent{Type: llm.StreamEventAudioDelta, Index: 0, AudioDelta: audio.Data, AudioMediaType: audio.MediaType})
			}
		}
	}

	if len(message.ToolCall) != 0 {
		if d.contentOpen {
			return nil, errors.New("Gemini Live tool call arrived while content was open")
		}
		toolEvents, err := d.decodeToolCalls(message.ToolCall)
		if err != nil {
			return nil, err
		}
		events = append(events, toolEvents...)
	}

	if message.Usage != nil {
		if !d.responseOpen {
			events = append(events, llm.StreamEvent{Type: llm.StreamEventResponseStart, Model: d.model})
			d.responseOpen = true
		}
		usage := *message.Usage
		events = append(events, llm.StreamEvent{Type: llm.StreamEventUsage, Usage: &usage})
	}

	if content != nil && (content.TurnComplete || content.Interrupted) {
		if d.contentOpen {
			events = append(events, llm.StreamEvent{Type: llm.StreamEventContentStop, Index: 0})
			d.contentOpen = false
			d.contentKind = ""
		}
		stopReason := llm.StopReasonEndTurn
		if content.Interrupted {
			stopReason = llm.StopReasonUnknown
		}
		events = append(events, llm.StreamEvent{Type: llm.StreamEventResponseStop, StopReason: stopReason})
		d.responseOpen = false
	}

	if content == nil && message.Usage == nil && len(message.ToolCall) == 0 && len(events) == 0 {
		return nil, fmt.Errorf("Gemini Live server message has no portable realtime content")
	}
	return events, nil
}
func (d *LiveStreamDecoder) decodeToolCalls(data json.RawMessage) ([]llm.StreamEvent, error) {
	var wire liveToolCallEnvelope
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, fmt.Errorf("decode Gemini Live tool call: %w", err)
	}
	if len(wire.FunctionCalls) == 0 {
		return nil, errors.New("Gemini Live tool call contains no function calls")
	}
	var events []llm.StreamEvent
	if !d.responseOpen {
		events = append(events, llm.StreamEvent{Type: llm.StreamEventResponseStart, Model: d.model})
		d.responseOpen = true
	}
	for index, call := range wire.FunctionCalls {
		if call.ID == "" || call.Name == "" {
			return nil, errors.New("Gemini Live function call is missing id or name")
		}
		args := call.Args
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		if !json.Valid(args) {
			return nil, fmt.Errorf("Gemini Live function call %q has invalid arguments", call.Name)
		}
		events = append(events,
			llm.StreamEvent{Type: llm.StreamEventToolCallStart, Index: index, Block: llm.ToolCallBlock{ID: call.ID, Name: call.Name, Arguments: json.RawMessage(`{}`)}},
			llm.StreamEvent{Type: llm.StreamEventToolCallDelta, Index: index, ToolCallDelta: &llm.ToolCallDelta{ID: call.ID, Name: call.Name, ArgumentsDelta: string(args)}},
			llm.StreamEvent{Type: llm.StreamEventContentStop, Index: index},
		)
	}
	events = append(events, llm.StreamEvent{Type: llm.StreamEventResponseStop, StopReason: llm.StopReasonToolUse})
	d.responseOpen = false
	return events, nil
}

const geminiLivePath = "/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"

type GeminiBridge struct {
	bearerTokens BearerTokenResolver
}

func NewGeminiBridge(bearerTokens BearerTokenResolver) *GeminiBridge {
	return &GeminiBridge{bearerTokens: bearerTokens}
}

// ServeOpenAIRealtimeToGemini establishes the Gemini Live upstream before
// upgrading the downstream connection. Failures returned from this method are
// therefore safe for route fallback. After the downstream upgrade succeeds,
// the bridge owns the session and reports failures as Realtime error events.
func (b *GeminiBridge) ServeOpenAIRealtimeToGemini(w http.ResponseWriter, r *http.Request, target provider.Target, requestedModel, targetModel string) error {
	if target.EffectiveProtocol() != provider.ProtocolGemini {
		return fmt.Errorf("realtime bridge target %q is not Gemini", target.ID)
	}
	noteRequestLogTarget(r.Context(), target)
	upstreamURL, header, err := b.upstreamHandshake(r.Context(), target)
	if err != nil {
		return err
	}
	upstream, _, err := Dial(r.Context(), upstreamURL, header)
	if err != nil {
		return fmt.Errorf("dial Gemini Live upstream: %w", err)
	}

	downstream, err := Accept(w, r)
	if err != nil {
		_ = upstream.Close()
		return fmt.Errorf("upgrade OpenAI Realtime downstream: %w", err)
	}
	defer downstream.Close()
	defer upstream.Close()

	if err := sendSessionCreated(downstream, r.Context(), requestedModel); err != nil {
		// The downstream socket is already upgraded, so report the failure as
		// a Realtime error event instead of leaving the session silent.
		if payload, encodeErr := EncodeRealtimeError("session_error", err.Error()); encodeErr == nil {
			_ = downstream.WriteText(r.Context(), payload)
		}
	}

	bridge := NewRealtimeSessionBridge(targetModel)
	b.runSession(r.Context(), downstream, upstream, bridge)
	return nil
}
func sendSessionCreated(downstream *Conn, ctx context.Context, model string) error {
	created, err := EncodeRealtimeSessionCreated(model)
	if err != nil {
		return err
	}
	return downstream.WriteText(ctx, created)
}
func (b *GeminiBridge) upstreamHandshake(ctx context.Context, target provider.Target) (string, http.Header, error) {
	u, err := url.Parse(target.BaseURL)
	if err != nil {
		return "", nil, fmt.Errorf("parse Gemini base URL: %w", err)
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "wss", "ws":
	default:
		return "", nil, fmt.Errorf("unsupported Gemini base URL scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return "", nil, errors.New("Gemini base URL is missing host")
	}
	u.Path = geminiLivePath
	u.RawPath = ""
	query := u.Query()
	query.Del("key")
	u.RawQuery = query.Encode()

	header := make(http.Header)
	if b.bearerTokens != nil {
		token, found, resolveErr := b.bearerTokens.BearerToken(ctx, target.ID)
		if resolveErr != nil {
			return "", nil, fmt.Errorf("resolve Gemini Live OAuth token: %w", resolveErr)
		}
		if found && strings.TrimSpace(token) != "" {
			header.Set("Authorization", "Bearer "+token)
			return u.String(), header, nil
		}
	}
	if strings.TrimSpace(target.APIKey) == "" {
		return "", nil, errors.New("Gemini Live target has no usable credential")
	}
	header.Set("X-Goog-Api-Key", target.APIKey)
	return u.String(), header, nil
}
func (b *GeminiBridge) runSession(ctx context.Context, downstream, upstream *Conn, bridge *RealtimeSessionBridge) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	setupReady := make(chan struct{})
	var setupReadyOnce sync.Once
	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		errCh <- b.clientToGemini(ctx, downstream, upstream, bridge, setupReady)
	}()
	go func() {
		defer wg.Done()
		errCh <- b.geminiToClient(ctx, upstream, downstream, bridge, setupReady, &setupReadyOnce)
	}()

	err := <-errCh
	if err != nil && !errors.Is(err, ErrClosed) && !errors.Is(err, context.Canceled) {
		payload, encodeErr := EncodeRealtimeError("translation_error", err.Error())
		if encodeErr == nil {
			errorCtx, errorCancel := context.WithTimeout(context.Background(), time.Second)
			_ = downstream.WriteText(errorCtx, payload)
			errorCancel()
		}
	}
	cancel()
	_ = downstream.Close()
	_ = upstream.Close()
	wg.Wait()
}
func (b *GeminiBridge) clientToGemini(ctx context.Context, downstream, upstream *Conn, bridge *RealtimeSessionBridge, setupReady <-chan struct{}) error {
	for {
		message, err := downstream.ReadText(ctx)
		if err != nil {
			return err
		}
		for {
			payloads, translateErr := bridge.ClientMessage(message)
			if errors.Is(translateErr, ErrRealtimeSetupPending) {
				select {
				case <-setupReady:
					continue
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if translateErr != nil {
				return translateErr
			}
			for _, payload := range payloads {
				if err := upstream.WriteText(ctx, payload); err != nil {
					return err
				}
			}
			break
		}
	}
}
func (b *GeminiBridge) geminiToClient(ctx context.Context, upstream, downstream *Conn, bridge *RealtimeSessionBridge, setupReady chan struct{}, setupReadyOnce *sync.Once) error {
	for {
		message, err := upstream.ReadText(ctx)
		if err != nil {
			return err
		}
		payloads, err := bridge.ServerMessage(message)
		if err != nil {
			return err
		}
		if bridge.SetupComplete() {
			setupReadyOnce.Do(func() { close(setupReady) })
		}
		for _, payload := range payloads {
			if err := downstream.WriteText(ctx, payload); err != nil {
				return err
			}
		}
	}
}
