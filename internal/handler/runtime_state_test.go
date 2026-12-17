package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/domain/responsestate"
)

// These tests pin the gateway-hosted state surface (stored responses +
// conversations) directly against Runtime. The e2e suite drives it over HTTP;
// here the same behaviour is checked at the call site the handlers use, so a
// regression names the function that broke instead of a browser timeout.

func newTestRuntime(t *testing.T) *Runtime {
	t.Helper()
	// No upstream client: every case below is served entirely from state.
	return New(nil, nil)
}

func mustStoreResponse(t *testing.T, runtime *Runtime, id string, record responsestate.Record) {
	t.Helper()
	if err := runtime.responseState.SaveResponse(context.Background(), id, record); err != nil {
		t.Fatalf("seed response %q: %v", id, err)
	}
}

func TestHandleStoredResponseGetDeleteAndFallthrough(t *testing.T) {
	runtime := newTestRuntime(t)
	payload := []byte(`{"id":"resp_seeded","object":"response","status":"completed"}`)
	mustStoreResponse(t, runtime, "resp_seeded", responsestate.Record{
		Payload: payload,
		Status:  "completed",
	})

	status, body, handled, err := runtime.HandleStoredResponse(context.Background(), "GET", "/v1/responses/resp_seeded")
	if err != nil {
		t.Fatalf("GET stored response error = %v", err)
	}
	if !handled || status != 200 {
		t.Fatalf("GET stored response = (handled %v, status %d), want (true, 200)", handled, status)
	}
	if string(body) != string(payload) {
		t.Fatalf("GET stored response body = %s, want %s", body, payload)
	}

	// Unknown ids are not handled: the request falls through to the upstream
	// so a native provider can still resolve an id the gateway never stored.
	if _, _, handled, err := runtime.HandleStoredResponse(context.Background(), "GET", "/v1/responses/resp_unknown"); err != nil || handled {
		t.Fatalf("GET unknown response = (handled %v, err %v), want (false, nil)", handled, err)
	}

	// /v1/responses/compact is a real upstream endpoint, not a state lookup.
	for _, path := range []string{
		"/v1/responses/",
		"/v1/responses/compact",
		"/v1/responses/resp_seeded/extra",
		"/v1/chat/completions",
	} {
		if _, _, handled, _ := runtime.HandleStoredResponse(context.Background(), "GET", path); handled {
			t.Fatalf("GET %q was handled; want fallthrough", path)
		}
	}

	if _, _, handled, _ := runtime.HandleStoredResponse(context.Background(), "PUT", "/v1/responses/resp_seeded"); handled {
		t.Fatal("PUT stored response was handled; want fallthrough")
	}

	status, body, handled, err = runtime.HandleStoredResponse(context.Background(), "DELETE", "/v1/responses/resp_seeded")
	if err != nil {
		t.Fatalf("DELETE stored response error = %v", err)
	}
	if !handled || status != http.StatusOK {
		t.Fatalf("DELETE stored response = (handled %v, status %d), want (true, 200)", handled, status)
	}
	var deleted map[string]any
	if err := json.Unmarshal(body, &deleted); err != nil {
		t.Fatalf("decode DELETE body: %v", err)
	}
	if deleted["id"] != "resp_seeded" || deleted["object"] != "response.deleted" || deleted["deleted"] != true {
		t.Fatalf("DELETE body = %v", deleted)
	}

	if _, err := runtime.responseState.LoadResponse(context.Background(), "resp_seeded"); !errors.Is(err, responsestate.ErrNotFound) {
		t.Fatalf("response after DELETE error = %v, want ErrNotFound", err)
	}
}

func TestHandleStoredResponseEmptyPayloadIsNotFound(t *testing.T) {
	runtime := newTestRuntime(t)
	// A record with metadata but no payload is a reservation, not a response
	// the client can read back.
	mustStoreResponse(t, runtime, "resp_reserved", responsestate.Record{Status: "queued"})

	status, body, handled, err := runtime.HandleStoredResponse(context.Background(), "GET", "/v1/responses/resp_reserved")
	if err != nil {
		t.Fatalf("GET reserved response error = %v", err)
	}
	if !handled || status != 404 {
		t.Fatalf("GET reserved response = (handled %v, status %d), want (true, 404)", handled, status)
	}
	var payload map[string]map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode not-found body: %v", err)
	}
	if payload["error"]["code"] != "response_not_found" {
		t.Fatalf("not-found code = %v", payload["error"]["code"])
	}
}

func TestHandleStoredResponseRejectsUncancellableResponse(t *testing.T) {
	runtime := newTestRuntime(t)
	mustStoreResponse(t, runtime, "resp_done", responsestate.Record{
		Payload: []byte(`{"id":"resp_done"}`),
		Status:  "completed",
	})

	// No live job to cancel, but the response exists: the client asked for an
	// operation that cannot apply, which is a 400 rather than a silent 200.
	status, body, handled, err := runtime.HandleStoredResponse(context.Background(), "POST", "/v1/responses/resp_done/cancel")
	if err != nil {
		t.Fatalf("cancel completed response error = %v", err)
	}
	if !handled || status != 400 {
		t.Fatalf("cancel completed response = (handled %v, status %d), want (true, 400)", handled, status)
	}
	var payload map[string]map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode cancel body: %v", err)
	}
	if payload["error"]["code"] != "response_not_cancellable" {
		t.Fatalf("cancel code = %v", payload["error"]["code"])
	}

	if _, _, handled, _ := runtime.HandleStoredResponse(context.Background(), "POST", "/v1/responses/resp_missing/cancel"); handled {
		t.Fatal("cancel of unknown response was handled; want fallthrough")
	}
	if _, _, handled, _ := runtime.HandleStoredResponse(context.Background(), "GET", "/v1/responses/resp_done/cancel"); handled {
		t.Fatal("GET on /cancel was handled; want fallthrough")
	}
}

func TestHandleStoredResponseCancelsRunningBackgroundJob(t *testing.T) {
	runtime := newTestRuntime(t)
	started := make(chan struct{})
	id := startBlockingBackgroundJob(t, runtime, started, make(chan struct{}))

	status, body, handled, err := runtime.HandleStoredResponse(context.Background(), "POST", "/v1/responses/"+id+"/cancel")
	if err != nil {
		t.Fatalf("cancel background response error = %v", err)
	}
	if !handled || status != 200 {
		t.Fatalf("cancel background response = (handled %v, status %d), want (true, 200)", handled, status)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode cancel payload: %v", err)
	}
	if payload["id"] != id || payload["status"] != "cancelled" {
		t.Fatalf("cancel payload = %v, want id %q status cancelled", payload, id)
	}

	record, err := runtime.responseState.LoadResponse(context.Background(), id)
	if err != nil {
		t.Fatalf("load cancelled response: %v", err)
	}
	if record.Status != "cancelled" || record.Continuable {
		t.Fatalf("cancelled record = (status %q, continuable %v), want (cancelled, false)", record.Status, record.Continuable)
	}
}

func TestHandleConversationLifecycle(t *testing.T) {
	runtime := newTestRuntime(t)

	status, body, handled, err := runtime.HandleConversation(context.Background(), "POST", "/v1/conversations",
		[]byte(`{"metadata":{"tenant":"acme"},"items":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]}`))
	if err != nil {
		t.Fatalf("create conversation error = %v", err)
	}
	if !handled || status != 200 {
		t.Fatalf("create conversation = (handled %v, status %d), want (true, 200)", handled, status)
	}
	var created conversationObject
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatalf("decode created conversation: %v", err)
	}
	if !strings.HasPrefix(created.ID, "conv_") || created.Object != "conversation" || created.Metadata["tenant"] != "acme" {
		t.Fatalf("created conversation = %+v", created)
	}

	status, body, handled, err = runtime.HandleConversation(context.Background(), "GET", "/v1/conversations/"+created.ID, nil)
	if err != nil {
		t.Fatalf("retrieve conversation error = %v", err)
	}
	if !handled || status != 200 {
		t.Fatalf("retrieve conversation = (handled %v, status %d), want (true, 200)", handled, status)
	}
	var retrieved conversationObject
	if err := json.Unmarshal(body, &retrieved); err != nil {
		t.Fatalf("decode retrieved conversation: %v", err)
	}
	if retrieved.ID != created.ID {
		t.Fatalf("retrieved id = %q, want %q", retrieved.ID, created.ID)
	}
	stored, err := runtime.responseState.LoadConversation(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("load conversation: %v", err)
	}
	if len(stored.Messages) != 1 || !stored.Continuable {
		t.Fatalf("stored conversation = (%d messages, continuable %v), want (1, true)", len(stored.Messages), stored.Continuable)
	}

	status, body, handled, err = runtime.HandleConversation(context.Background(), "POST", "/v1/conversations/"+created.ID,
		[]byte(`{"metadata":{"tenant":"globex"}}`))
	if err != nil {
		t.Fatalf("update conversation error = %v", err)
	}
	if !handled || status != 200 {
		t.Fatalf("update conversation = (handled %v, status %d), want (true, 200)", handled, status)
	}
	var updated conversationObject
	if err := json.Unmarshal(body, &updated); err != nil {
		t.Fatalf("decode updated conversation: %v", err)
	}
	if updated.Metadata["tenant"] != "globex" {
		t.Fatalf("updated metadata = %v, want tenant=globex", updated.Metadata)
	}

	status, body, handled, err = runtime.HandleConversation(context.Background(), "DELETE", "/v1/conversations/"+created.ID, nil)
	if err != nil {
		t.Fatalf("delete conversation error = %v", err)
	}
	if !handled || status != 200 {
		t.Fatalf("delete conversation = (handled %v, status %d), want (true, 200)", handled, status)
	}
	var deleted map[string]any
	if err := json.Unmarshal(body, &deleted); err != nil {
		t.Fatalf("decode delete body: %v", err)
	}
	if deleted["object"] != "conversation.deleted" || deleted["deleted"] != true {
		t.Fatalf("delete body = %v", deleted)
	}

	status, body, handled, err = runtime.HandleConversation(context.Background(), "GET", "/v1/conversations/"+created.ID, nil)
	if err != nil {
		t.Fatalf("retrieve deleted conversation error = %v", err)
	}
	if !handled || status != 404 {
		t.Fatalf("retrieve deleted conversation = (handled %v, status %d), want (true, 404)", handled, status)
	}
	var missing map[string]map[string]any
	if err := json.Unmarshal(body, &missing); err != nil {
		t.Fatalf("decode not-found body: %v", err)
	}
	if missing["error"]["code"] != "conversation_not_found" {
		t.Fatalf("not-found code = %v", missing["error"]["code"])
	}
}

func TestHandleConversationFallthrough(t *testing.T) {
	runtime := newTestRuntime(t)
	for _, request := range []struct{ method, path string }{
		{"GET", "/v1/conversations"},                // the collection is POST-only
		{"PUT", "/v1/conversations/conv_x"},         // unsupported method
		{"GET", "/v1/conversations/conv_x/items"},   // nested path
		{"GET", "/v1/chat/completions"},             // not a conversation path
		{"POST", "/v1/conversations/conv_x/conv_y"}, // extra segment
	} {
		if _, _, handled, _ := runtime.HandleConversation(context.Background(), request.method, request.path, nil); handled {
			t.Fatalf("%s %s was handled; want fallthrough", request.method, request.path)
		}
	}
}

func TestHandleConversationValidatesMetadataAndItems(t *testing.T) {
	tooManyEntries := map[string]string{}
	for i := 0; i < 17; i++ {
		tooManyEntries[fmt.Sprintf("k%d", i)] = "v"
	}
	encodedMetadata := func(metadata map[string]string) []byte {
		body, err := json.Marshal(map[string]any{"metadata": metadata})
		if err != nil {
			t.Fatalf("encode metadata: %v", err)
		}
		return body
	}
	twentyOneItems := make([]string, 0, 21)
	for i := 0; i < 21; i++ {
		twentyOneItems = append(twentyOneItems, `{"type":"message","role":"user","content":[{"type":"input_text","text":"x"}]}`)
	}

	for name, testCase := range map[string][]byte{
		"17 metadata entries": encodedMetadata(tooManyEntries),
		"65-character key":    encodedMetadata(map[string]string{strings.Repeat("k", 65): "v"}),
		"513-character value": encodedMetadata(map[string]string{"k": strings.Repeat("v", 513)}),
		"21 initial items":    []byte(`{"items":[` + strings.Join(twentyOneItems, ",") + `]}`),
		"malformed body":      []byte(`{"metadata":`),
	} {
		runtime := newTestRuntime(t)
		status, _, handled, err := runtime.HandleConversation(context.Background(), "POST", "/v1/conversations", testCase)
		if err == nil {
			t.Fatalf("%s: error = nil, want a validation error", name)
		}
		if !handled {
			t.Fatalf("%s: handled = false, want true (rejected inline, not delegated)", name)
		}
		if status != 0 {
			t.Fatalf("%s: status = %d, want 0 (the caller writes the error)", name, status)
		}
	}
}

func TestHandleConversationAllowsExactly16MetadataEntries(t *testing.T) {
	runtime := newTestRuntime(t)
	entries := map[string]string{}
	for i := 0; i < 16; i++ {
		entries[fmt.Sprintf("k%d", i)] = strings.Repeat("v", 512)
	}
	body, err := json.Marshal(map[string]any{"metadata": entries})
	if err != nil {
		t.Fatalf("encode metadata: %v", err)
	}
	if _, _, handled, err := runtime.HandleConversation(context.Background(), "POST", "/v1/conversations", body); err != nil || !handled {
		t.Fatalf("16 metadata entries at the limits = (handled %v, err %v), want (true, nil)", handled, err)
	}
}

// startBlockingBackgroundJob launches a background response whose upstream work
// blocks until the test closes it, and returns the response id. The work signals
// `started` so the caller can act while the job is genuinely in flight.
func startBlockingBackgroundJob(t *testing.T, runtime *Runtime, started, release chan struct{}) string {
	t.Helper()
	plan := responseStatePlan{
		state:   &llm.ResponseState{Store: true, Background: true},
		history: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "hello"}}}},
	}
	response, err := runtime.startBackgroundResponses("gpt-test", plan, func(ctx context.Context) (provider.UpstreamCallResponse, llm.Response, error) {
		close(started)
		select {
		case <-release:
			return provider.UpstreamCallResponse{StatusCode: 200}, llm.Response{
				Content:    []llm.ContentBlock{llm.TextBlock{Text: "done"}},
				StopReason: llm.StopReasonEndTurn,
			}, nil
		case <-ctx.Done():
			return provider.UpstreamCallResponse{}, llm.Response{}, ctx.Err()
		}
	})
	if err != nil {
		t.Fatalf("start background response: %v", err)
	}
	var payload struct{ ID string }
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		t.Fatalf("decode queued payload: %v", err)
	}
	if payload.ID == "" {
		t.Fatal("queued payload has no response id")
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("background worker never started")
	}
	return payload.ID
}

func TestBackgroundResponsePersistsTerminalState(t *testing.T) {
	runtime := newTestRuntime(t)
	plan := responseStatePlan{
		state:   &llm.ResponseState{Store: true, Background: true},
		history: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "hello"}}}},
	}
	response, err := runtime.startBackgroundResponses("gpt-test", plan, func(context.Context) (provider.UpstreamCallResponse, llm.Response, error) {
		return provider.UpstreamCallResponse{StatusCode: 200}, llm.Response{
			Content:    []llm.ContentBlock{llm.TextBlock{Text: "done"}},
			StopReason: llm.StopReasonEndTurn,
		}, nil
	})
	if err != nil {
		t.Fatalf("start background response: %v", err)
	}
	var queued struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(response.Body, &queued); err != nil {
		t.Fatalf("decode queued payload: %v", err)
	}
	if response.StatusCode != 200 || queued.Status != "queued" {
		t.Fatalf("queued response = (status %d, payload status %q), want (200, queued)", response.StatusCode, queued.Status)
	}

	record := waitForResponseStatus(t, runtime, queued.ID, "completed")
	if !record.Continuable {
		t.Fatal("completed background response is not continuable; text-only content must stay continuable")
	}
	if len(record.Messages) != 2 {
		t.Fatalf("retained messages = %d, want 2 (user turn + assistant reply)", len(record.Messages))
	}
}

func TestBackgroundResponseFailsWithoutStoreOrBackground(t *testing.T) {
	runtime := newTestRuntime(t)
	for name, state := range map[string]*llm.ResponseState{
		"store=false":      {Store: false, Background: true},
		"background=false": {Store: true, Background: false},
		"state is nil":     nil,
	} {
		if _, err := runtime.startBackgroundResponses("gpt-test", responseStatePlan{state: state},
			func(context.Context) (provider.UpstreamCallResponse, llm.Response, error) {
				t.Fatalf("%s: work ran for an invalid background request", name)
				return provider.UpstreamCallResponse{}, llm.Response{}, nil
			}); err == nil {
			t.Fatalf("%s: error = nil, want a rejection", name)
		}
	}
}

func TestDeletedBackgroundResponseIsNotRecreatedByWorker(t *testing.T) {
	runtime := newTestRuntime(t)
	started, release := make(chan struct{}), make(chan struct{})
	id := startBlockingBackgroundJob(t, runtime, started, release)

	// Deletion cancels the job before removing the record. The worker therefore
	// observes a cancelled context and must exit without writing a terminal
	// response back over the deletion.
	if _, _, handled, err := runtime.HandleStoredResponse(context.Background(), "DELETE", "/v1/responses/"+id); err != nil || !handled {
		t.Fatalf("DELETE in-flight response = (handled %v, err %v), want (true, nil)", handled, err)
	}
	close(release)

	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := runtime.responseState.LoadResponse(context.Background(), id)
		if errors.Is(err, responsestate.ErrNotFound) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("deleted response state = (err %v), want it to stay deleted", err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// And the job registry must not retain a dead entry either.
	runtime.backgroundMu.Lock()
	_, stillRegistered := runtime.background[id]
	runtime.backgroundMu.Unlock()
	if stillRegistered {
		t.Fatal("deleted background job is still registered")
	}
}

func TestBackgroundJobRegistryIsEmptyAfterCompletion(t *testing.T) {
	runtime := newTestRuntime(t)
	plan := responseStatePlan{state: &llm.ResponseState{Store: true, Background: true}}
	response, err := runtime.startBackgroundResponses("gpt-test", plan, func(context.Context) (provider.UpstreamCallResponse, llm.Response, error) {
		return provider.UpstreamCallResponse{StatusCode: 200}, llm.Response{
			Content:    []llm.ContentBlock{llm.TextBlock{Text: "done"}},
			StopReason: llm.StopReasonEndTurn,
		}, nil
	})
	if err != nil {
		t.Fatalf("start background response: %v", err)
	}
	var queued struct{ ID string }
	if err := json.Unmarshal(response.Body, &queued); err != nil {
		t.Fatalf("decode queued payload: %v", err)
	}
	waitForResponseStatus(t, runtime, queued.ID, "completed")

	deadline := time.Now().Add(5 * time.Second)
	for {
		runtime.backgroundMu.Lock()
		remaining := len(runtime.background)
		runtime.backgroundMu.Unlock()
		if remaining == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("background registry still holds %d job(s) after completion", remaining)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitForResponseStatus polls until the stored record reports want, so the
// assertion is about the persisted outcome rather than goroutine timing.
func waitForResponseStatus(t *testing.T, runtime *Runtime, id, want string) responsestate.Record {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		record, err := runtime.responseState.LoadResponse(context.Background(), id)
		if err == nil && record.Status == want && len(record.Payload) != 0 {
			// The payload is written before the status in setBackgroundStatus and
			// in the same SaveResponse call on the terminal path, so a matching
			// status already implies a readable body.
			if json.Valid(record.Payload) {
				return record
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("response %q never reached status %q (last err %v, last record %+v)", id, want, err, record)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
