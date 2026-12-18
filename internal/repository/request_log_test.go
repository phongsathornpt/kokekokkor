package repository

import (
	"context"
	"testing"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/requestlog"
)

func TestRequestLogArchiveRoundTripAndUpsert(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	timestamp := time.Date(2026, 12, 18, 10, 20, 30, 123456789, time.UTC)
	pending := requestlog.Entry{
		ID:        "log-archive-1",
		Timestamp: timestamp,
		RequestID: "req-archive",
		Method:    "POST",
		Endpoint:  "/v1/chat/completions",
		Protocol:  "openai",
		Source:    "Antigravity",
		Model:     "portable",
		Stream:    true,
		Route: []requestlog.Attempt{
			{ProviderID: "primary", Protocol: "openai", Model: "gpt-4o-mini"},
			{ProviderID: "backup", Protocol: "anthropic", Model: "claude-sonnet"},
		},
		Status: requestlog.StatusPending,
	}
	if err := store.SaveRequestLog(ctx, pending); err != nil {
		t.Fatalf("SaveRequestLog pending: %v", err)
	}
	final := pending
	final.Status = requestlog.StatusSuccess
	final.StatusCode = 200
	final.ProviderID = "backup"
	final.ProviderProtocol = "anthropic"
	final.UpstreamModel = "claude-sonnet"
	final.Duration = 125 * time.Millisecond
	final.Bytes = 2048
	if err := store.SaveRequestLog(ctx, final); err != nil {
		t.Fatalf("SaveRequestLog final: %v", err)
	}

	entries, err := store.LoadRequestLogs(ctx)
	if err != nil {
		t.Fatalf("LoadRequestLogs: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("archived entries = %d, want 1 (upsert)", len(entries))
	}
	got := entries[0]
	if got.Status != requestlog.StatusSuccess || got.StatusCode != 200 || got.ProviderID != "backup" {
		t.Fatalf("upserted entry = %+v", got)
	}
	if !got.Timestamp.Equal(timestamp) || got.Duration != final.Duration || got.Bytes != final.Bytes {
		t.Fatalf("timing round trip = %+v", got)
	}
	if len(got.Route) != 2 || got.Route[1].ProviderID != "backup" || got.Route[1].Protocol != "anthropic" {
		t.Fatalf("route round trip = %+v", got.Route)
	}
	if got.RequestID != "req-archive" || !got.Stream || got.Source != "Antigravity" || got.UpstreamModel != "claude-sonnet" {
		t.Fatalf("metadata round trip = %+v", got)
	}

	loaded, found, err := store.LoadRequestLog(ctx, "log-archive-1")
	if err != nil || !found {
		t.Fatalf("LoadRequestLog = (%+v, %v, %v)", loaded, found, err)
	}
	if loaded.ID != "log-archive-1" || loaded.Status != requestlog.StatusSuccess {
		t.Fatalf("LoadRequestLog entry = %+v", loaded)
	}
	if _, found, err := store.LoadRequestLog(ctx, "missing"); err != nil || found {
		t.Fatalf("missing LoadRequestLog = (%v, %v)", found, err)
	}

	if err := store.SaveRequestLog(ctx, requestlog.Entry{}); err == nil {
		t.Fatal("SaveRequestLog accepted empty ID")
	}
}

func TestRequestLogArchiveOrdersNewestFirst(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	for i, id := range []string{"oldest", "middle", "newest"} {
		if err := store.SaveRequestLog(ctx, requestlog.Entry{
			ID:        id,
			Timestamp: base.Add(time.Duration(i) * time.Second),
			Status:    requestlog.StatusSuccess,
		}); err != nil {
			t.Fatalf("SaveRequestLog %s: %v", id, err)
		}
	}
	entries, err := store.LoadRequestLogs(ctx)
	if err != nil {
		t.Fatalf("LoadRequestLogs: %v", err)
	}
	if len(entries) != 3 || entries[0].ID != "newest" || entries[1].ID != "middle" || entries[2].ID != "oldest" {
		t.Fatalf("ordered entries = %+v", entries)
	}
}
