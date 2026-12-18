package usecase

import (
	"testing"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/requestlog"
)

func TestRequestLogServiceRecordsPendingAndCompletedEntries(t *testing.T) {
	service := NewRequestLogService(2)
	start := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	pending := requestlog.Entry{
		ID:        "req-1",
		Timestamp: start,
		RequestID: "request-1",
		Endpoint:  "/v1/chat/completions",
		Protocol:  "openai",
		Model:     "gpt-4o",
		Status:    requestlog.StatusPending,
		Route: []requestlog.Attempt{
			{ProviderID: "primary", Protocol: "openai", Model: "gpt-4o-mini"},
			{ProviderID: "fallback", Protocol: "anthropic", Model: "claude-sonnet"},
		},
	}
	service.Record(pending)

	snapshot := service.Snapshot(requestlog.Filter{})
	if len(snapshot.Entries) != 1 || snapshot.Entries[0].Status != requestlog.StatusPending {
		t.Fatalf("pending snapshot = %+v", snapshot)
	}
	if snapshot.Stats.Pending != 1 || snapshot.Stats.Total != 1 || snapshot.Stats.Fallbacks != 1 {
		t.Fatalf("pending stats = %+v", snapshot.Stats)
	}
	if snapshot.Version == 0 {
		t.Fatal("pending snapshot version = 0, want incrementing version")
	}
	pendingVersion := snapshot.Version

	completed := pending
	completed.Status = requestlog.StatusSuccess
	completed.StatusCode = 200
	completed.Duration = 120 * time.Millisecond
	completed.Bytes = 2048
	completed.ProviderID = "fallback"
	completed.ProviderProtocol = "anthropic"
	completed.UpstreamModel = "claude-sonnet"
	service.Record(completed)

	snapshot = service.Snapshot(requestlog.Filter{})
	if len(snapshot.Entries) != 1 || snapshot.Entries[0].Status != requestlog.StatusSuccess {
		t.Fatalf("completed snapshot = %+v", snapshot)
	}
	if snapshot.Stats.Success != 1 || snapshot.Stats.Pending != 0 || snapshot.Stats.AvgDuration != 120*time.Millisecond || snapshot.Stats.TotalBytes != 2048 {
		t.Fatalf("completed stats = %+v", snapshot.Stats)
	}
	if snapshot.Version <= pendingVersion {
		t.Fatalf("completed version = %d, want > %d", snapshot.Version, pendingVersion)
	}

	// Capacity keeps only the newest entries.
	service.Record(requestlog.Entry{ID: "req-2", Timestamp: start.Add(time.Second), Status: requestlog.StatusError, StatusCode: 502, ProviderID: "primary", Protocol: "openai", ProviderProtocol: "openai"})
	service.Record(requestlog.Entry{ID: "req-3", Timestamp: start.Add(2 * time.Second), Status: requestlog.StatusSuccess, StatusCode: 200, ProviderID: "fallback", ProviderProtocol: "anthropic"})
	snapshot = service.Snapshot(requestlog.Filter{})
	if len(snapshot.Entries) != 2 || snapshot.Entries[0].ID != "req-3" || snapshot.Entries[1].ID != "req-2" {
		t.Fatalf("bounded snapshot entries = %+v", snapshot.Entries)
	}
	if snapshot.Stats.Error != 1 || snapshot.Stats.Success != 1 {
		t.Fatalf("bounded stats = %+v", snapshot.Stats)
	}
}

func TestRequestLogServiceGetReturnsClonedEntry(t *testing.T) {
	service := NewRequestLogService(2)
	service.Record(requestlog.Entry{
		ID:         "req-get",
		Status:     requestlog.StatusPending,
		ProviderID: "primary",
		Route: []requestlog.Attempt{
			{ProviderID: "primary", Protocol: "openai", Model: "gpt-4o-mini"},
		},
	})
	got, ok := service.Get("req-get")
	if !ok || got.Status != requestlog.StatusPending || len(got.Route) != 1 {
		t.Fatalf("Get pending = (%+v, %v)", got, ok)
	}
	got.Route[0].ProviderID = "mutated"

	again, ok := service.Get("req-get")
	if !ok || again.Route[0].ProviderID != "primary" {
		t.Fatalf("Get returned mutable route slice: %+v", again.Route)
	}

	service.Record(requestlog.Entry{
		ID:         "req-get",
		Status:     requestlog.StatusSuccess,
		ProviderID: "primary",
		Route:      again.Route,
	})
	got, ok = service.Get("req-get")
	if !ok || got.Status != requestlog.StatusSuccess {
		t.Fatalf("Get updated = (%+v, %v)", got, ok)
	}
	if _, ok := service.Get("missing"); ok {
		t.Fatal("Get(missing) reported found")
	}
	if _, ok := service.Get(""); ok {
		t.Fatal("Get(empty) reported found")
	}
	var nilService *RequestLogService
	if _, ok := nilService.Get("req-get"); ok {
		t.Fatal("nil service Get reported found")
	}
}

func TestRequestLogServiceNotifiesSubscribers(t *testing.T) {
	service := NewRequestLogService(2)
	updates, cancel := service.Subscribe()
	defer cancel()

	service.Record(requestlog.Entry{ID: "notify-1", Status: requestlog.StatusPending})
	select {
	case <-updates:
	case <-time.After(time.Second):
		t.Fatal("subscriber did not receive record notification")
	}

	service.Record(requestlog.Entry{ID: "notify-1", Status: requestlog.StatusSuccess})
	select {
	case <-updates:
	case <-time.After(time.Second):
		t.Fatal("subscriber did not receive update notification")
	}

	cancel()
	if _, ok := <-updates; ok {
		t.Fatal("cancelled subscriber channel stayed open")
	}
	// Cancelling twice is idempotent.
	cancel()

	var nilService *RequestLogService
	closed, stop := nilService.Subscribe()
	if _, ok := <-closed; ok {
		t.Fatal("nil service subscriber channel stayed open")
	}
	stop()
}

func TestRequestLogServiceFiltersAndStats(t *testing.T) {
	service := NewRequestLogService(20)
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	service.Record(requestlog.Entry{
		ID: "a", Timestamp: base, Endpoint: "/v1/chat/completions", Protocol: "openai",
		Model: "gpt-4o", ProviderID: "openai-primary", ProviderProtocol: "openai", UpstreamModel: "gpt-4o-mini",
		Status: requestlog.StatusSuccess, StatusCode: 200, Duration: 50 * time.Millisecond,
		Route: []requestlog.Attempt{{ProviderID: "openai-primary", Protocol: "openai", Model: "gpt-4o-mini"}},
	})
	service.Record(requestlog.Entry{
		ID: "b", Timestamp: base.Add(time.Second), Endpoint: "/v1/messages", Protocol: "anthropic",
		Model: "claude-sonnet", ProviderID: "anthropic-primary", ProviderProtocol: "anthropic", UpstreamModel: "claude-sonnet-4",
		Status: requestlog.StatusError, StatusCode: 502, Error: "upstream timeout",
		Route: []requestlog.Attempt{{ProviderID: "anthropic-primary", Protocol: "anthropic", Model: "claude-sonnet-4"}},
	})
	service.Record(requestlog.Entry{
		ID: "c", Timestamp: base.Add(2 * time.Second), Endpoint: "/v1beta/models/gemini:text", Protocol: "gemini",
		Model: "gemini-pro", Status: requestlog.StatusPending,
		Route: []requestlog.Attempt{{ProviderID: "openai-primary", Protocol: "openai", Model: "gpt-4o-mini"}},
	})

	snapshot := service.Snapshot(requestlog.Filter{Query: "timeout"})
	if len(snapshot.Entries) != 1 || snapshot.Entries[0].ID != "b" {
		t.Fatalf("query snapshot = %+v", snapshot.Entries)
	}
	providerSnapshot := service.Snapshot(requestlog.Filter{Provider: "openai-primary"})
	if len(providerSnapshot.Entries) != 2 {
		t.Fatalf("provider snapshot = %+v", providerSnapshot.Entries)
	}
	statusSnapshot := service.Snapshot(requestlog.Filter{Status: "pending"})
	if len(statusSnapshot.Entries) != 1 || statusSnapshot.Entries[0].ID != "c" {
		t.Fatalf("status snapshot = %+v", statusSnapshot.Entries)
	}
	if statusSnapshot.Stats.Total != 1 || statusSnapshot.Stats.Pending != 1 {
		t.Fatalf("status stats = %+v", statusSnapshot.Stats)
	}
	if got := statusSnapshot.Providers; len(got) != 2 || got[0] != "anthropic-primary" || got[1] != "openai-primary" {
		t.Fatalf("providers = %v", got)
	}
	limited := service.Snapshot(requestlog.Filter{Limit: 1})
	if len(limited.Entries) != 1 || limited.Entries[0].ID != "c" || limited.Stats.Total != 3 {
		t.Fatalf("limited snapshot = %+v", limited)
	}
}
