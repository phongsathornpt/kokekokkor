package logs

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

func renderLogsPage(t *testing.T, data model.LogsData) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Page(data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render logs page: %v", err)
	}
	return buf.String()
}

func TestLogsPageRendersRequestModelRouteAndProvider(t *testing.T) {
	html := renderLogsPage(t, model.LogsData{
		Query:       "portable",
		Provider:    "backup",
		Protocol:    "openai",
		Status:      "success",
		Providers:   []string{"backup", "primary"},
		Total:       3,
		Success:     2,
		Errors:      1,
		Fallbacks:   1,
		SuccessRate: "67%",
		AvgLatency:  "125 ms",
		TotalBytes:  "2.0 KB",
		Entries: []model.LogEntryView{{
			ID:        "log-1",
			Timestamp: "2026-12-18 10:20:30",
			Date:      "2026-12-18",
			Clock:     "10:20:30",
			RequestID: "req-abc123",
			Method:    "POST",
			Endpoint:  "/v1/chat/completions",
			Protocol:  "openai",
			Source:    "Antigravity",
			Model:     "portable",
			Stream:    true,
			Route: []model.LogAttemptView{
				{ProviderID: "primary", Protocol: "openai", Model: "gpt-4o-mini"},
				{ProviderID: "backup", Protocol: "anthropic", Model: "claude-sonnet"},
				{ProviderID: "tertiary", Protocol: "gemini", Model: "gemini-2.5-pro"},
			},
			ProviderID:       "backup",
			ProviderProtocol: "anthropic",
			UpstreamModel:    "claude-sonnet",
			Status:           "success",
			StatusCode:       200,
			Duration:         "125 ms",
			DurationMS:       125,
			Bytes:            "1.8 KB",
			Fallback:         true,
		}},
	})
	for _, want := range []string{
		`data-logs-page`,
		`data-logs-live-url="/admin/logs/live"`,
		`data-logs-stream-url="/admin/logs/stream"`,
		`data-logs-refresh-ms="2000"`,
		`data-logs-updated`,
		`data-logs-error`,
		`data-logs-retry`,
		`data-logs-new-logs-wrapper`,
		`data-logs-new-logs-label`,
		`>Live Logs</h1>`,
		`data-logs-autorefresh`,
		`Showing 1 of 3`,
		`data-logs-show-all`,
		`name="limit" value="100"`,
		`data-logs-live-content`,
		`data-logs-scroll`,
		`tabindex="0"`,
		`data-log-id="log-1"`,
		`data-logs-autorefresh`,
		`data-logs-filter="query"`,
		`value="portable"`,
		`data-logs-filter="provider"`,
		`<option value="backup" selected`,
		`data-logs-filter="protocol"`,
		`<option value="openai" selected`,
		`data-logs-filter="status"`,
		`<option value="success" selected`,
		`>Clear</span>`,
		`>67%</div>`,
		`>125 ms</div>`,
		`>2.0 KB transferred</div>`,
		`>2026-12-18</div>`,
		`>10:20:30</div>`,
		`/v1/chat/completions`,
		`req-abc123`,
		`>Antigravity</span>`,
		`SSE`,
		`>portable</div>`,
		`>claude-sonnet</span>`,
		`>primary</span>`,
		`>backup</span>`,
		`+1 more`,
		`Route plan: primary (openai) · gpt-4o-mini → backup (anthropic) · claude-sonnet → tertiary (gemini) · gemini-2.5-pro`,
		`>anthropic</span>`,
		`>Success</span>`,
		`HTTP 200`,
		`3-step fallback chain`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("logs page missing %q", want)
		}
	}
}

func TestLogsPageEmptyAndFilteredStates(t *testing.T) {
	empty := renderLogsPage(t, model.LogsData{})
	for _, want := range []string{
		"Live Logs",
		"No requests logged yet.",
		"data-logs-autorefresh",
	} {
		if !strings.Contains(empty, want) {
			t.Errorf("empty logs page missing %q", want)
		}
	}
	if strings.Contains(empty, ">Clear</span>") {
		t.Error("unfiltered empty state must not show Clear")
	}

	filtered := renderLogsPage(t, model.LogsData{Query: "missing", Provider: "all", Status: "all"})
	for _, want := range []string{
		"No requests match these filters.",
		"Clear or adjust the filters to see recent traffic.",
		">Clear</span>",
	} {
		if !strings.Contains(filtered, want) {
			t.Errorf("filtered empty logs page missing %q", want)
		}
	}
	if strings.Contains(filtered, "No requests logged yet.") {
		t.Error("filtered empty state showed the unfiltered copy")
	}
}

func TestLogsPageLivePanelOmitsPageChrome(t *testing.T) {
	var buf bytes.Buffer
	if err := LivePanel(model.LogsData{}).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render live panel: %v", err)
	}
	html := buf.String()
	if !strings.Contains(html, "data-logs-live-content") || !strings.Contains(html, "No requests logged yet.") {
		t.Fatalf("live panel = %s", html)
	}
	if strings.Contains(html, "data-logs-page") || strings.Contains(html, "<form") {
		t.Error("live panel re-rendered the outer page or filter form")
	}
}

func TestLogsPageRendersDetailDrawerAndRowTrigger(t *testing.T) {
	html := renderLogsPage(t, model.LogsData{Entries: []model.LogEntryView{{
		ID:        "log-detail-1",
		RequestID: "req-detail",
		Model:     "portable",
		Status:    "success",
	}}})
	for _, want := range []string{
		`data-log-detail-drawer`,
		`data-log-detail-dialog`,
		`data-close-log-detail`,
		`data-log-detail-body`,
		`id="log-detail-title"`,
		`data-log-detail="log-detail-1"`,
		`aria-label="View details for request req-detail"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("logs page missing detail affordance %q", want)
		}
	}
}

func TestLogDetailFragmentRendersRoutePlanAndError(t *testing.T) {
	var buf bytes.Buffer
	entry := model.LogEntryView{
		ID:        "log-1",
		Timestamp: "2026-12-18 10:20:30",
		RequestID: "req-abc123",
		Method:    "POST",
		Endpoint:  "/v1/chat/completions",
		Protocol:  "openai",
		Source:    "Antigravity",
		Model:     "portable",
		Stream:    true,
		Route: []model.LogAttemptView{
			{ProviderID: "primary", Protocol: "openai", Model: "gpt-4o-mini"},
			{ProviderID: "backup", Protocol: "anthropic", Model: "claude-sonnet"},
		},
		ProviderID:       "backup",
		ProviderProtocol: "anthropic",
		UpstreamModel:    "claude-sonnet",
		Status:           "error",
		StatusCode:       502,
		Duration:         "125 ms",
		Bytes:            "2.0 KB",
		Error:            "HTTP 502 Bad Gateway",
		Fallback:         true,
	}
	if err := Detail(entry).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render log detail: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		`data-log-detail-content`,
		`POST /v1/chat/completions`,
		`#req-abc123`,
		`portable`,
		`claude-sonnet`,
		`primary`,
		`backup`,
		`Serving`,
		`2-step fallback chain`,
		`Error</h3>`,
		`HTTP 502 Bad Gateway`,
		`125 ms latency`,
		`2.0 KB transferred`,
		`SSE stream`,
		`Antigravity`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("log detail missing %q", want)
		}
	}

	buf.Reset()
	if err := Detail(model.LogEntryView{Model: "—", Status: "pending"}).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render empty log detail: %v", err)
	}
	empty := buf.String()
	if !strings.Contains(empty, "No upstream route plan was resolved for this request.") {
		t.Error("empty detail missing route fallback copy")
	}
	if strings.Contains(empty, "Serving") || strings.Contains(empty, "Error</h3>") {
		t.Error("empty detail rendered serving/error sections")
	}
}

func TestLogEntryStatusLabel(t *testing.T) {
	cases := map[string]string{
		"success": "Success",
		"error":   "Error",
		"pending": "Pending",
		"custom":  "custom",
	}
	for status, want := range cases {
		if got := (model.LogEntryView{Status: status}).StatusLabel(); got != want {
			t.Errorf("StatusLabel(%q) = %q, want %q", status, got, want)
		}
	}
}
