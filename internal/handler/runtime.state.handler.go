package handler

// runtime.state.handler.go — stored responses and conversations:
// /v1/responses/{id} and /v1/conversations handlers, request-state
// resolution, history bounding, and the in-memory fallback store.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/responsestate"
)

type conversationRequest struct {
	Metadata map[string]string `json:"metadata"`
	Items    json.RawMessage   `json:"items"`
}
type conversationObject struct {
	ID        string            `json:"id"`
	Object    string            `json:"object"`
	CreatedAt int64             `json:"created_at"`
	Metadata  map[string]string `json:"metadata"`
}

func (r *Runtime) HandleConversation(ctx context.Context, method, path string, body []byte) (int, []byte, bool, error) {
	trimmed := strings.TrimPrefix(path, "/v1/conversations")
	if trimmed == path {
		return 0, nil, false, nil
	}
	if trimmed == "" || trimmed == "/" {
		if method != http.MethodPost {
			return 0, nil, false, nil
		}
		return r.createConversation(ctx, body)
	}
	id := strings.Trim(strings.TrimPrefix(trimmed, "/"), "/")
	if id == "" || strings.Contains(id, "/") {
		return 0, nil, false, nil
	}
	switch method {
	case http.MethodGet:
		return r.retrieveConversation(ctx, id)
	case http.MethodPost:
		return r.updateConversation(ctx, id, body)
	case http.MethodDelete:
		return r.deleteConversation(ctx, id)
	default:
		return 0, nil, false, nil
	}
}
func (r *Runtime) createConversation(ctx context.Context, body []byte) (int, []byte, bool, error) {
	var request conversationRequest
	if len(body) != 0 {
		if err := json.Unmarshal(body, &request); err != nil {
			return 0, nil, true, fmt.Errorf("decode conversation create request: %w", err)
		}
	}
	if err := validateConversationMetadata(request.Metadata); err != nil {
		return 0, nil, true, err
	}
	var messages []llm.Message
	if len(request.Items) != 0 && string(request.Items) != "null" {
		decoded, err := DecodeConversationItems(request.Items)
		if err != nil {
			return 0, nil, true, fmt.Errorf("decode conversation items: %w", err)
		}
		if len(decoded) > 20 {
			return 0, nil, true, fmt.Errorf("conversation create supports at most 20 initial items")
		}
		messages = decoded
	}
	id, err := newConversationID()
	if err != nil {
		return 0, nil, true, err
	}
	conversation := responsestate.Conversation{
		ID:          id,
		CreatedAt:   time.Now(),
		Metadata:    cloneConversationMetadata(request.Metadata),
		Messages:    messages,
		Continuable: true,
	}
	if err := r.responseState.SaveConversation(ctx, conversation); err != nil {
		return 0, nil, true, err
	}
	encoded, err := json.Marshal(conversationJSON(conversation))
	return http.StatusOK, encoded, true, err
}
func (r *Runtime) retrieveConversation(ctx context.Context, id string) (int, []byte, bool, error) {
	conversation, err := r.responseState.LoadConversation(ctx, id)
	if errors.Is(err, responsestate.ErrNotFound) {
		return conversationNotFound(id)
	}
	if err != nil {
		return 0, nil, true, err
	}
	encoded, err := json.Marshal(conversationJSON(conversation))
	return http.StatusOK, encoded, true, err
}
func (r *Runtime) updateConversation(ctx context.Context, id string, body []byte) (int, []byte, bool, error) {
	conversation, err := r.responseState.LoadConversation(ctx, id)
	if errors.Is(err, responsestate.ErrNotFound) {
		return conversationNotFound(id)
	}
	if err != nil {
		return 0, nil, true, err
	}
	var request struct {
		Metadata map[string]string `json:"metadata"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return 0, nil, true, fmt.Errorf("decode conversation update request: %w", err)
	}
	if err := validateConversationMetadata(request.Metadata); err != nil {
		return 0, nil, true, err
	}
	conversation.Metadata = cloneConversationMetadata(request.Metadata)
	if err := r.responseState.SaveConversation(ctx, conversation); err != nil {
		return 0, nil, true, err
	}
	encoded, err := json.Marshal(conversationJSON(conversation))
	return http.StatusOK, encoded, true, err
}
func (r *Runtime) deleteConversation(ctx context.Context, id string) (int, []byte, bool, error) {
	if err := r.responseState.DeleteConversation(ctx, id); errors.Is(err, responsestate.ErrNotFound) {
		return conversationNotFound(id)
	} else if err != nil {
		return 0, nil, true, err
	}
	encoded, err := json.Marshal(map[string]any{
		"id":      id,
		"object":  "conversation.deleted",
		"deleted": true,
	})
	return http.StatusOK, encoded, true, err
}
func conversationJSON(conversation responsestate.Conversation) conversationObject {
	return conversationObject{
		ID:        conversation.ID,
		Object:    "conversation",
		CreatedAt: conversation.CreatedAt.Unix(),
		Metadata:  cloneConversationMetadata(conversation.Metadata),
	}
}
func conversationNotFound(id string) (int, []byte, bool, error) {
	encoded, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": fmt.Sprintf("conversation %q was not found", id),
			"type":    "invalid_request_error",
			"code":    "conversation_not_found",
		},
	})
	return http.StatusNotFound, encoded, true, err
}
func validateConversationMetadata(metadata map[string]string) error {
	if len(metadata) > 16 {
		return fmt.Errorf("conversation metadata supports at most 16 entries")
	}
	for key, value := range metadata {
		if len(key) > 64 {
			return fmt.Errorf("conversation metadata key exceeds 64 characters")
		}
		if len(value) > 512 {
			return fmt.Errorf("conversation metadata value for %q exceeds 512 characters", key)
		}
	}
	return nil
}
func newConversationID() (string, error) {
	var raw [18]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate conversation id: %w", err)
	}
	return "conv_" + base64.RawURLEncoding.EncodeToString(raw[:]), nil
}
func (r *Runtime) HandleStoredResponse(ctx context.Context, method, path string) (int, []byte, bool, error) {
	trimmed := strings.TrimPrefix(path, "/v1/responses/")
	if trimmed == path || trimmed == "" {
		return 0, nil, false, nil
	}
	if trimmed == "compact" {
		return 0, nil, false, nil
	}
	if strings.HasSuffix(trimmed, "/cancel") {
		id := strings.TrimSuffix(trimmed, "/cancel")
		if id == "" || strings.Contains(id, "/") || method != http.MethodPost {
			return 0, nil, false, nil
		}
		cancelled, err := r.cancelBackgroundResponse(ctx, id)
		if err != nil {
			return 0, nil, true, err
		}
		if !cancelled {
			if _, loadErr := r.responseState.LoadResponse(ctx, id); loadErr == nil {
				payload, marshalErr := json.Marshal(map[string]any{
					"error": map[string]any{
						"message": "response " + id + " is not cancellable",
						"type":    "invalid_request_error",
						"code":    "response_not_cancellable",
					},
				})
				return http.StatusBadRequest, payload, true, marshalErr
			} else if !errors.Is(loadErr, responsestate.ErrNotFound) {
				return 0, nil, true, loadErr
			}
			return 0, nil, false, nil
		}
		record, err := r.responseState.LoadResponse(ctx, id)
		if err != nil {
			return 0, nil, true, err
		}
		return http.StatusOK, append([]byte(nil), record.Payload...), true, nil
	}
	if strings.Contains(trimmed, "/") {
		return 0, nil, false, nil
	}
	switch method {
	case http.MethodGet:
		record, err := r.responseState.LoadResponse(ctx, trimmed)
		if errors.Is(err, responsestate.ErrNotFound) {
			return 0, nil, false, nil
		}
		if err != nil {
			return 0, nil, true, err
		}
		if len(record.Payload) == 0 {
			return responseNotFound(trimmed)
		}
		return http.StatusOK, append([]byte(nil), record.Payload...), true, nil
	case http.MethodDelete:
		// Cancel first: removing the job before deletion stops the worker from
		// recreating a terminal response after the resource has been deleted.
		if _, err := r.cancelBackgroundResponse(ctx, trimmed); err != nil {
			return 0, nil, true, err
		}
		if err := r.responseState.DeleteResponse(ctx, trimmed); errors.Is(err, responsestate.ErrNotFound) {
			return 0, nil, false, nil
		} else if err != nil {
			return 0, nil, true, err
		}
		payload, err := json.Marshal(map[string]any{
			"id":      trimmed,
			"object":  "response.deleted",
			"deleted": true,
		})
		return http.StatusOK, payload, true, err
	default:
		return 0, nil, false, nil
	}
}
func responseNotFound(id string) (int, []byte, bool, error) {
	payload, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": "response " + id + " was not found",
			"type":    "invalid_request_error",
			"code":    "response_not_found",
		},
	})
	return http.StatusNotFound, payload, true, err
}

type memoryResponseStateStore struct {
	mu            sync.RWMutex
	responses     map[string]responsestate.Record
	conversations map[string]responsestate.Conversation
}

func newMemoryResponseStateStore() *memoryResponseStateStore {
	return &memoryResponseStateStore{
		responses:     make(map[string]responsestate.Record),
		conversations: make(map[string]responsestate.Conversation),
	}
}
func (s *memoryResponseStateStore) LoadResponse(_ context.Context, id string) (responsestate.Record, error) {
	s.mu.RLock()
	record, ok := s.responses[id]
	expired := ok && !record.ExpiresAt.IsZero() && time.Now().After(record.ExpiresAt)
	s.mu.RUnlock()
	if !ok {
		return responsestate.Record{}, responsestate.ErrNotFound
	}
	if expired {
		s.mu.Lock()
		delete(s.responses, id)
		s.mu.Unlock()
		return responsestate.Record{}, responsestate.ErrNotFound
	}
	record.Messages = cloneStateMessages(record.Messages)
	record.Payload = append([]byte(nil), record.Payload...)
	return record, nil
}
func (s *memoryResponseStateStore) SaveResponse(_ context.Context, id string, record responsestate.Record) error {
	if id == "" {
		return fmt.Errorf("response state id must not be empty")
	}
	record.Messages = cloneStateMessages(record.Messages)
	record.Payload = append([]byte(nil), record.Payload...)
	if record.ExpiresAt.IsZero() {
		record.ExpiresAt = time.Now().Add(responsestate.DefaultRetention)
	}
	s.mu.Lock()
	s.responses[id] = record
	s.mu.Unlock()
	return nil
}
func (s *memoryResponseStateStore) DeleteResponse(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.responses[id]; !ok {
		return responsestate.ErrNotFound
	}
	delete(s.responses, id)
	return nil
}

type responseStatePlan struct {
	state        *llm.ResponseState
	history      []llm.Message
	conversation *responsestate.Conversation
}

func (r *Runtime) resolveResponsesState(ctx context.Context, request llm.Request) (llm.Request, responseStatePlan, error) {
	state := request.ResponseState
	if state == nil {
		return request, responseStatePlan{}, nil
	}
	instructionCount := state.InstructionMessages
	if instructionCount < 0 || instructionCount > len(request.Messages) {
		return llm.Request{}, responseStatePlan{}, fmt.Errorf("invalid Responses instruction boundary")
	}
	instructions := append([]llm.Message(nil), request.Messages[:instructionCount]...)
	current := append([]llm.Message(nil), request.Messages[instructionCount:]...)

	var prior []llm.Message
	var conversation *responsestate.Conversation
	if state.ConversationID != "" {
		loaded, err := r.responseState.LoadConversation(ctx, state.ConversationID)
		if err != nil {
			if errors.Is(err, responsestate.ErrNotFound) {
				return llm.Request{}, responseStatePlan{}, fmt.Errorf("conversation %q was not found", state.ConversationID)
			}
			return llm.Request{}, responseStatePlan{}, err
		}
		if !loaded.Continuable {
			return llm.Request{}, responseStatePlan{}, fmt.Errorf("conversation %q contains provider state that cannot be continued cross-protocol", state.ConversationID)
		}
		prior = loaded.Messages
		conversation = &loaded
	} else if state.PreviousResponseID != "" {
		record, err := r.responseState.LoadResponse(ctx, state.PreviousResponseID)
		if err != nil {
			if errors.Is(err, responsestate.ErrNotFound) {
				return llm.Request{}, responseStatePlan{}, fmt.Errorf("previous_response_id %q was not found", state.PreviousResponseID)
			}
			return llm.Request{}, responseStatePlan{}, err
		}
		if !record.Continuable {
			return llm.Request{}, responseStatePlan{}, fmt.Errorf("previous_response_id %q contains provider state that cannot be continued cross-protocol", state.PreviousResponseID)
		}
		prior = record.Messages
	}

	request.Messages = make([]llm.Message, 0, len(instructions)+len(prior)+len(current))
	request.Messages = append(request.Messages, instructions...)
	request.Messages = append(request.Messages, prior...)
	request.Messages = append(request.Messages, current...)
	request.ResponseState = nil

	history := make([]llm.Message, 0, len(prior)+len(current)+1)
	history = append(history, prior...)
	history = append(history, current...)
	history = boundStateHistory(history)
	return request, responseStatePlan{state: state, history: history, conversation: conversation}, nil
}
func (r *Runtime) persistResponsesState(ctx context.Context, plan responseStatePlan, response llm.Response) error {
	if plan.state == nil {
		return nil
	}
	response.ID = NormalizeResponsesID(response.ID)
	message, continuable := responseStateAssistantMessage(response.Content)
	history := append([]llm.Message(nil), plan.history...)
	if len(message.Content) != 0 {
		history = append(history, message)
	}
	history = boundStateHistory(history)
	if plan.conversation != nil {
		conversation := *plan.conversation
		conversation.Messages = history
		conversation.Continuable = continuable
		if err := r.responseState.SaveConversation(ctx, conversation); err != nil {
			return err
		}
	}
	if !plan.state.Store {
		return nil
	}
	payload, err := EncodeResponsesResponse(response)
	if err != nil {
		return err
	}
	status := "completed"
	if response.StopReason == llm.StopReasonMaxTokens {
		status = "incomplete"
	}
	retention := responsestate.DefaultRetention
	if plan.state.Background {
		retention = responsestate.BackgroundRetention
	}
	return r.responseState.SaveResponse(ctx, response.ID, responsestate.Record{
		Messages:    history,
		Continuable: continuable,
		Payload:     payload,
		Status:      status,
		ExpiresAt:   time.Now().Add(retention),
	})
}

// maxStateHistoryMessages bounds retained response/conversation history so
// long-running threads cost O(1) amortized per turn instead of re-copying an
// ever-growing transcript (O(T^2) total). The head message (system/developer
// instructions) is preserved; the tail keeps the most recent turns.
const maxStateHistoryMessages = 200

func boundStateHistory(history []llm.Message) []llm.Message {
	if len(history) <= maxStateHistoryMessages {
		return history
	}
	keep := make([]llm.Message, 0, maxStateHistoryMessages)
	keep = append(keep, history[0])
	keep = append(keep, history[len(history)-(maxStateHistoryMessages-1):]...)
	return keep
}
func responseStateAssistantMessage(content []llm.ContentBlock) (llm.Message, bool) {
	message := llm.Message{Role: llm.RoleAssistant}
	continuable := true
	for _, block := range content {
		switch block.(type) {
		case llm.TextBlock, llm.ToolCallBlock:
			message.Content = append(message.Content, block)
		case llm.ReasoningBlock, llm.WebSearchCallBlock:
			continuable = false
		default:
			continuable = false
		}
	}
	return message, continuable
}
func cloneStateMessages(messages []llm.Message) []llm.Message {
	result := make([]llm.Message, len(messages))
	for i, message := range messages {
		result[i] = message
		result[i].Content = append([]llm.ContentBlock(nil), message.Content...)
	}
	return result
}
func (s *memoryResponseStateStore) LoadConversation(_ context.Context, id string) (responsestate.Conversation, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	conversation, ok := s.conversations[id]
	if !ok {
		return responsestate.Conversation{}, responsestate.ErrNotFound
	}
	conversation.Messages = cloneStateMessages(conversation.Messages)
	conversation.Metadata = cloneConversationMetadata(conversation.Metadata)
	return conversation, nil
}
func (s *memoryResponseStateStore) SaveConversation(_ context.Context, conversation responsestate.Conversation) error {
	if conversation.ID == "" {
		return fmt.Errorf("conversation id must not be empty")
	}
	conversation.Messages = cloneStateMessages(conversation.Messages)
	conversation.Metadata = cloneConversationMetadata(conversation.Metadata)
	s.mu.Lock()
	s.conversations[conversation.ID] = conversation
	s.mu.Unlock()
	return nil
}
func (s *memoryResponseStateStore) DeleteConversation(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.conversations[id]; !ok {
		return responsestate.ErrNotFound
	}
	delete(s.conversations, id)
	return nil
}
func cloneConversationMetadata(metadata map[string]string) map[string]string {
	if len(metadata) == 0 {
		return nil
	}
	result := make(map[string]string, len(metadata))
	for key, value := range metadata {
		result[key] = value
	}
	return result
}

type responseStateStreamTool struct {
	id        string
	name      string
	initial   json.RawMessage
	arguments strings.Builder
}
type responseStateStreamAccumulator struct {
	responseID  string
	model       string
	usage       llm.Usage
	stopReason  llm.StopReason
	text        map[int]*strings.Builder
	tools       map[int]*responseStateStreamTool
	nonportable bool
}

func newResponseStateStreamAccumulator() *responseStateStreamAccumulator {
	return &responseStateStreamAccumulator{
		text:  make(map[int]*strings.Builder),
		tools: make(map[int]*responseStateStreamTool),
	}
}
func (a *responseStateStreamAccumulator) Observe(event llm.StreamEvent) error {
	switch event.Type {
	case llm.StreamEventResponseStart:
		a.responseID = event.ResponseID
		a.model = event.Model
	case llm.StreamEventContentStart:
		switch block := event.Block.(type) {
		case llm.TextBlock:
			var builder strings.Builder
			builder.WriteString(block.Text)
			a.text[event.Index] = &builder
		case llm.ReasoningBlock:
			a.nonportable = true
		default:
			a.nonportable = true
		}
	case llm.StreamEventTextDelta:
		builder := a.text[event.Index]
		if builder == nil {
			return fmt.Errorf("response state text delta for unopened block %d", event.Index)
		}
		builder.WriteString(event.TextDelta)
	case llm.StreamEventToolCallStart:
		block, ok := event.Block.(llm.ToolCallBlock)
		if !ok {
			return fmt.Errorf("response state tool start contains %T", event.Block)
		}
		a.tools[event.Index] = &responseStateStreamTool{
			id:      block.ID,
			name:    block.Name,
			initial: append(json.RawMessage(nil), block.Arguments...),
		}
	case llm.StreamEventToolCallDelta:
		tool := a.tools[event.Index]
		if tool == nil || event.ToolCallDelta == nil {
			return fmt.Errorf("response state tool delta for unopened block %d", event.Index)
		}
		tool.arguments.WriteString(event.ToolCallDelta.ArgumentsDelta)
	case llm.StreamEventUsage:
		if event.Usage != nil {
			a.usage = *event.Usage
		}
	case llm.StreamEventResponseStop:
		a.stopReason = event.StopReason
	case llm.StreamEventReasoningDelta:
		a.nonportable = true
	}
	return nil
}
func (a *responseStateStreamAccumulator) Persist(ctx context.Context, runtime *Runtime, plan responseStatePlan) error {
	if plan.state == nil {
		return nil
	}
	if a.responseID == "" {
		return fmt.Errorf("streamed response state is missing response id")
	}
	indexSet := make(map[int]struct{}, len(a.text)+len(a.tools))
	for index := range a.text {
		indexSet[index] = struct{}{}
	}
	for index := range a.tools {
		indexSet[index] = struct{}{}
	}
	indexes := make([]int, 0, len(indexSet))
	for index := range indexSet {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)

	content := make([]llm.ContentBlock, 0, len(indexes))
	for _, index := range indexes {
		if text := a.text[index]; text != nil {
			content = append(content, llm.TextBlock{Text: text.String()})
			continue
		}
		tool := a.tools[index]
		arguments := json.RawMessage(tool.arguments.String())
		if len(arguments) == 0 {
			arguments = append(json.RawMessage(nil), tool.initial...)
		}
		if len(arguments) == 0 {
			arguments = json.RawMessage(`{}`)
		}
		if !json.Valid(arguments) {
			return fmt.Errorf("streamed response state tool %q has invalid arguments", tool.name)
		}
		content = append(content, llm.ToolCallBlock{
			ID:        tool.id,
			Name:      tool.name,
			Arguments: arguments,
		})
	}
	if a.nonportable {
		content = append(content, llm.ReasoningBlock{})
	}
	if a.stopReason == "" {
		return fmt.Errorf("streamed response state is missing stop reason")
	}
	return runtime.persistResponsesState(ctx, plan, llm.Response{
		ID:                 a.responseID,
		PreviousResponseID: plan.state.PreviousResponseID,
		ConversationID:     plan.state.ConversationID,
		Model:              a.model,
		Content:            content,
		StopReason:         a.stopReason,
		Usage:              a.usage,
	})
}
