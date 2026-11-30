package usecase_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/responsestate"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
)

func TestResponseStateServiceFallsBackToMemory(t *testing.T) {
	service := usecase.NewResponseStateService(nil)
	ctx := context.Background()

	if err := service.SaveResponse(ctx, "resp_1", responsestate.Record{Status: "completed"}); err != nil {
		t.Fatalf("save response: %v", err)
	}
	record, err := service.LoadResponse(ctx, "resp_1")
	if err != nil {
		t.Fatalf("load response: %v", err)
	}
	if record.Status != "completed" {
		t.Fatalf("status = %q, want completed", record.Status)
	}
	if err := service.DeleteResponse(ctx, "resp_1"); err != nil {
		t.Fatalf("delete response: %v", err)
	}
	if _, err := service.LoadResponse(ctx, "resp_1"); !errors.Is(err, responsestate.ErrNotFound) {
		t.Fatalf("load deleted response = %v, want ErrNotFound", err)
	}
}

func TestResponseStateServiceRoundTripsConversations(t *testing.T) {
	service := usecase.NewResponseStateService(nil)
	ctx := context.Background()

	conversation := responsestate.Conversation{
		ID:          "conv_1",
		CreatedAt:   time.Now(),
		Metadata:    map[string]string{"tenant": "acme"},
		Messages:    []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "hi"}}}},
		Continuable: true,
	}
	if err := service.SaveConversation(ctx, conversation); err != nil {
		t.Fatalf("save conversation: %v", err)
	}
	loaded, err := service.LoadConversation(ctx, "conv_1")
	if err != nil {
		t.Fatalf("load conversation: %v", err)
	}
	if loaded.Metadata["tenant"] != "acme" || len(loaded.Messages) != 1 || !loaded.Continuable {
		t.Fatalf("loaded conversation = %+v, want the saved fields", loaded)
	}
	if err := service.DeleteConversation(ctx, "conv_1"); err != nil {
		t.Fatalf("delete conversation: %v", err)
	}
	if _, err := service.LoadConversation(ctx, "conv_1"); !errors.Is(err, responsestate.ErrNotFound) {
		t.Fatalf("load deleted conversation = %v, want ErrNotFound", err)
	}
}

// Expired records disappear on read rather than accumulating, which is the one
// behaviour the in-memory fallback shares with the SQLite store.
func TestResponseStateServiceDropsExpiredResponses(t *testing.T) {
	service := usecase.NewResponseStateService(nil)
	ctx := context.Background()

	if err := service.SaveResponse(ctx, "resp_old", responsestate.Record{
		Status:    "completed",
		ExpiresAt: time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatalf("save expired response: %v", err)
	}
	if _, err := service.LoadResponse(ctx, "resp_old"); !errors.Is(err, responsestate.ErrNotFound) {
		t.Fatalf("load expired response = %v, want ErrNotFound", err)
	}
}

func TestResponseStateServiceRejectsEmptyIDs(t *testing.T) {
	service := usecase.NewResponseStateService(nil)
	ctx := context.Background()

	if err := service.SaveResponse(ctx, "", responsestate.Record{}); err == nil {
		t.Fatal("save response with empty id = nil, want an error")
	}
	if err := service.SaveConversation(ctx, responsestate.Conversation{}); err == nil {
		t.Fatal("save conversation with empty id = nil, want an error")
	}
}
