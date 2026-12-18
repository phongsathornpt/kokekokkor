package model

import "testing"

func TestLogEntryRouteSummaryHelpers(t *testing.T) {
	entry := LogEntryView{Route: []LogAttemptView{
		{ProviderID: "primary", Protocol: "openai", Model: "gpt-4o-mini"},
		{ProviderID: "backup", Protocol: "anthropic", Model: "claude-sonnet"},
		{ProviderID: "tertiary", Protocol: "gemini", Model: "gemini-2.5-pro"},
	}}
	visible := entry.VisibleRoute()
	if len(visible) != 2 || visible[0].ProviderID != "primary" || visible[1].ProviderID != "backup" {
		t.Fatalf("visible route = %+v", visible)
	}
	if got := entry.HiddenRouteCount(); got != 1 {
		t.Fatalf("hidden route count = %d, want 1", got)
	}
	wantChain := "primary (openai) · gpt-4o-mini → backup (anthropic) · claude-sonnet → tertiary (gemini) · gemini-2.5-pro"
	if got := entry.RouteChain(); got != wantChain {
		t.Fatalf("route chain = %q, want %q", got, wantChain)
	}

	short := LogEntryView{Route: []LogAttemptView{{ProviderID: "only"}}}
	if got := len(short.VisibleRoute()); got != 1 {
		t.Fatalf("short visible route length = %d", got)
	}
	if got := short.HiddenRouteCount(); got != 0 {
		t.Fatalf("short hidden route count = %d, want 0", got)
	}
	if got := (LogEntryView{}).RouteChain(); got != "" {
		t.Fatalf("empty route chain = %q", got)
	}
}

func TestLogsDataFilteredIncludesProtocol(t *testing.T) {
	if (LogsData{Protocol: "openai"}).Filtered() != true {
		t.Fatal("protocol filter should mark logs as filtered")
	}
	if (LogsData{Protocol: "all", Status: "all", Provider: "all"}).Filtered() != false {
		t.Fatal("all sentinel values should not mark logs as filtered")
	}
}

func TestLogsDataLoadMoreAndLimitValue(t *testing.T) {
	if got := (LogsData{}).LimitValue(); got != "100" {
		t.Fatalf("default limit value = %q, want 100", got)
	}
	if got := (LogsData{Limit: 250}).LimitValue(); got != "250" {
		t.Fatalf("limit value = %q, want 250", got)
	}
	more := LogsData{Limit: 100, Total: 487, Entries: make([]LogEntryView, 100)}
	if !more.CanLoadMore() {
		t.Fatal("truncated page should offer Load more")
	}
	all := LogsData{Limit: 500, Total: 487, Entries: make([]LogEntryView, 487)}
	if all.CanLoadMore() {
		t.Fatal("maximum page must not offer Load more")
	}
}
