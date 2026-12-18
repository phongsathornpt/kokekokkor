package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/requestlog"
)

func TestAdminLogsPageRendersSnapshotAndAppliesFilters(t *testing.T) {
	var captured requestlog.Filter
	reader := &stubLogReader{
		got: &captured,
		snapshot: requestlog.Snapshot{
			Entries: []requestlog.Entry{{
				ID:        "log-1",
				Timestamp: time.Date(2026, 12, 18, 10, 20, 30, 0, time.UTC),
				RequestID: "req-abc123",
				Method:    http.MethodPost,
				Endpoint:  "/v1/chat/completions",
				Protocol:  "openai",
				Source:    "Antigravity",
				Model:     "portable",
				Stream:    true,
				Route: []requestlog.Attempt{
					{ProviderID: "primary", Protocol: "openai", Model: "gpt-4o-mini"},
					{ProviderID: "backup", Protocol: "anthropic", Model: "claude-sonnet"},
				},
				ProviderID:       "backup",
				ProviderProtocol: "anthropic",
				UpstreamModel:    "claude-sonnet",
				Status:           requestlog.StatusError,
				StatusCode:       http.StatusBadGateway,
				Duration:         125 * time.Millisecond,
				Bytes:            2048,
				Error:            "HTTP 502 Bad Gateway",
			}},
			Stats: requestlog.Stats{
				Total:       1,
				Error:       1,
				Fallbacks:   1,
				AvgDuration: 125 * time.Millisecond,
				TotalBytes:  2048,
			},
			Providers: []string{"backup", "primary"},
		},
	}
	catalog := domaincatalog.Snapshot{
		Providers: []domaincatalog.Provider{{
			ID:       "catalog-provider",
			Protocol: "openai",
			BaseURL:  "https://catalog.example",
			Enabled:  true,
		}},
	}
	handler := NewRequestLogsAdminHandler(
		http.NotFoundHandler(),
		func(context.Context) (domaincatalog.Snapshot, error) { return catalog, nil },
		nil,
		reader,
	)

	request := httptest.NewRequest(http.MethodGet, "/admin/logs?q=portable&provider=backup&protocol=openai&status=error&limit=5", nil)
	request = request.WithContext(context.WithValue(request.Context(), sessionContextKey{}, "csrf-token"))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got := captured.Query; got != "portable" {
		t.Errorf("captured query = %q", got)
	}
	if captured.Provider != "backup" || captured.Protocol != "openai" || captured.Status != "error" || captured.Limit != 5 {
		t.Errorf("captured filter = %+v", captured)
	}
	if got := recorder.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	html := recorder.Body.String()
	for _, want := range []string{
		`<html`,
		`>Live Logs</h1>`,
		`data-logs-page`,
		`href="/admin/logs"`,
		`aria-current="page"`,
		`/v1/chat/completions`,
		`portable`,
		`gpt-4o-mini`,
		`claude-sonnet`,
		`data-logs-filter="protocol"`,
		`<option value="openai" selected`,
		`data-logs-filter="provider"`,
		`backup`,
		`primary`,
		`catalog-provider`,
		`>Error</span>`,
		`HTTP 502`,
		`HTTP 502 Bad Gateway`,
		`125 ms`,
		`2.0 KB`,
		`2-step fallback chain`,
		`name="csrf_token" value="csrf-token"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("admin logs page missing %q", want)
		}
	}
}

func TestAdminLogsLiveFragmentUsesPanelOnlyAndNormalizesFilters(t *testing.T) {
	loads := 0
	loadSnapshot := func(context.Context) (domaincatalog.Snapshot, error) {
		loads++
		return domaincatalog.Snapshot{}, nil
	}
	tests := []struct {
		name       string
		target     string
		wantQuery  string
		wantStatus string
		wantLimit  int
		wantText   string
	}{
		{
			name:      "unfiltered empty",
			target:    "/admin/logs/live?provider=all&status=all&limit=9999",
			wantLimit: 500,
			wantText:  "No requests logged yet.",
		},
		{
			name:       "filtered empty",
			target:     "/admin/logs/live?q=missing&provider=backup&status=error",
			wantQuery:  "missing",
			wantStatus: "error",
			wantLimit:  defaultAdminLogLimit,
			wantText:   "No requests match these filters.",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var captured requestlog.Filter
			reader := &stubLogReader{got: &captured}
			handler := NewRequestLogsAdminHandler(
				http.NotFoundHandler(),
				loadSnapshot,
				nil,
				reader,
			)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, tc.target, nil))

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", recorder.Code)
			}
			if captured.Query != tc.wantQuery || captured.Status != tc.wantStatus || captured.Limit != tc.wantLimit {
				t.Fatalf("filter = %+v", captured)
			}
			if captured.Provider != "" && captured.Provider != "backup" {
				t.Fatalf("provider = %q", captured.Provider)
			}
			if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q", got)
			}
			html := recorder.Body.String()
			if !strings.Contains(html, `data-logs-live-content`) || !strings.Contains(html, tc.wantText) {
				t.Fatalf("fragment missing expected panel/state: %s", html)
			}
			if strings.Contains(html, `data-logs-page`) || strings.Contains(html, `<html`) || strings.Contains(html, `<form`) {
				t.Fatalf("live fragment rendered full page chrome: %s", html)
			}
		})
	}
	if loads != 0 {
		t.Fatalf("live polling loaded the catalog snapshot %d times", loads)
	}
}

func TestAdminLogsDelegatesFallbackAndRejectsWrites(t *testing.T) {
	fallbackCalled := false
	fallback := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fallbackCalled = true
		w.Header().Set("X-Fallback", "yes")
		w.WriteHeader(http.StatusNoContent)
	})
	handler := NewRequestLogsAdminHandler(fallback, nil, nil, &stubLogReader{})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/providers", nil))
	if !fallbackCalled || rec.Code != http.StatusNoContent || rec.Header().Get("X-Fallback") != "yes" {
		t.Fatalf("fallback delegation = called:%v code:%d header:%q", fallbackCalled, rec.Code, rec.Header().Get("X-Fallback"))
	}

	for _, path := range []string{"/admin/logs", "/admin/logs/live"} {
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST %s status = %d, want 405", path, rec.Code)
		}
		if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
			t.Fatalf("POST %s Allow = %q", path, got)
		}
	}
}

func TestAdminLogsHandlesSnapshotFailureAndMissingDependencies(t *testing.T) {
	handler := NewRequestLogsAdminHandler(
		http.NotFoundHandler(),
		func(context.Context) (domaincatalog.Snapshot, error) {
			return domaincatalog.Snapshot{}, errors.New("boom")
		},
		nil,
		&stubLogReader{},
	)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/logs", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("snapshot failure status = %d, want 500", rec.Code)
	}

	// Missing snapshot/reader dependencies degrade to an empty page rather than panicking.
	rec = httptest.NewRecorder()
	NewRequestLogsAdminHandler(http.NotFoundHandler(), nil, nil, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/logs/live", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "No requests logged yet.") {
		t.Fatalf("degraded live page = (%d, %s)", rec.Code, rec.Body.String())
	}

	// No fallback handler means unknown paths are 404, matching the mux below it.
	rec = httptest.NewRecorder()
	NewRequestLogsAdminHandler(nil, nil, nil, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/other", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown path status = %d, want 404", rec.Code)
	}
}

func TestBuildAdminLogsDataSuccessRateAndFormatting(t *testing.T) {
	empty := buildAdminLogsData(requestlog.Filter{}, requestlog.Snapshot{}, domaincatalog.Snapshot{})
	if empty.SuccessRate != "—" || empty.AvgLatency != "—" || empty.TotalBytes != "0 B" {
		t.Fatalf("empty summary = %+v", empty)
	}
	data := buildAdminLogsData(requestlog.Filter{}, requestlog.Snapshot{
		Stats: requestlog.Stats{Total: 3, Success: 2, Error: 1, AvgDuration: 1500 * time.Millisecond},
	}, domaincatalog.Snapshot{})
	if data.SuccessRate != "67%" || data.AvgLatency != "1.50 s" {
		t.Fatalf("formatted summary = %+v", data)
	}

	durations := map[time.Duration]string{
		0:                       "—",
		500 * time.Microsecond:  "500 µs",
		125 * time.Millisecond:  "125 ms",
		1500 * time.Millisecond: "1.50 s",
	}
	for duration, want := range durations {
		if got := formatLogDuration(duration); got != want {
			t.Errorf("formatLogDuration(%v) = %q, want %q", duration, got, want)
		}
	}
	bytes := map[int64]string{
		0:       "0 B",
		512:     "512 B",
		2048:    "2.0 KB",
		1 << 20: "1.0 MB",
	}
	for size, want := range bytes {
		if got := formatLogBytes(size); got != want {
			t.Errorf("formatLogBytes(%d) = %q, want %q", size, got, want)
		}
	}
}

func TestParseAdminLogFilterIgnoresInvalidLimit(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/admin/logs?q=+portable+&provider=all&protocol=all&status=+ERROR+&limit=nope", nil)
	filter := parseAdminLogFilter(request)
	if filter.Query != "portable" || filter.Provider != "" || filter.Protocol != "" || filter.Status != "error" {
		t.Fatalf("filter = %+v", filter)
	}
	if filter.Limit != defaultAdminLogLimit {
		t.Fatalf("limit = %d, want %d", filter.Limit, defaultAdminLogLimit)
	}
}

type stubLogReader struct {
	snapshot requestlog.Snapshot
	got      *requestlog.Filter
}

func (s *stubLogReader) Snapshot(filter requestlog.Filter) requestlog.Snapshot {
	if s.got != nil {
		*s.got = filter
	}
	return s.snapshot
}
