package handler

import (
	"bufio"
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
		`name="limit" value="5"`,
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

func TestAdminLogsLiveFragmentSupportsConditionalRequests(t *testing.T) {
	var captured requestlog.Filter
	reader := &stubLogReader{
		got: &captured,
		snapshot: requestlog.Snapshot{
			Version: 7,
			Entries: []requestlog.Entry{{
				ID:        "log-1",
				Timestamp: time.Date(2026, 12, 18, 10, 20, 30, 0, time.UTC),
				Model:     "portable",
				Status:    requestlog.StatusSuccess,
			}},
			Stats: requestlog.Stats{Total: 1, Success: 1},
		},
	}
	handler := NewRequestLogsAdminHandler(
		http.NotFoundHandler(),
		func(context.Context) (domaincatalog.Snapshot, error) { return domaincatalog.Snapshot{}, nil },
		nil,
		reader,
	)

	first := httptest.NewRecorder()
	handler.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/admin/logs/live", nil))
	if first.Code != http.StatusOK {
		t.Fatalf("first status = %d, want 200", first.Code)
	}
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("live fragment response missing ETag")
	}
	if !strings.Contains(first.Body.String(), "portable") {
		t.Fatal("first live fragment missing rendered entry")
	}

	notModified := httptest.NewRequest(http.MethodGet, "/admin/logs/live", nil)
	notModified.Header.Set("If-None-Match", etag)
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, notModified)
	if second.Code != http.StatusNotModified {
		t.Fatalf("conditional status = %d, want 304", second.Code)
	}
	if second.Body.Len() != 0 {
		t.Fatalf("304 body = %q, want empty", second.Body.String())
	}
	if got := second.Header().Get("ETag"); got != etag {
		t.Fatalf("304 ETag = %q, want %q", got, etag)
	}

	changedFilter := httptest.NewRequest(http.MethodGet, "/admin/logs/live?status=error", nil)
	changedFilter.Header.Set("If-None-Match", etag)
	third := httptest.NewRecorder()
	handler.ServeHTTP(third, changedFilter)
	if third.Code != http.StatusOK {
		t.Fatalf("changed filter status = %d, want 200", third.Code)
	}
	if got := third.Header().Get("ETag"); got == etag || got == "" {
		t.Fatalf("changed filter ETag = %q, want a new ETag", got)
	}
	if captured.Status != "error" {
		t.Fatalf("captured filter = %+v", captured)
	}

	if !logsETagMatches(`"other", `+etag, etag) || !logsETagMatches("*", etag) {
		t.Fatal("ETag list/wildcard matching failed")
	}
	if logsETagMatches(`"other"`, etag) {
		t.Fatal("unrelated ETag matched")
	}
}

func TestAdminLogsDetailRendersRetainedEntry(t *testing.T) {
	entry := requestlog.Entry{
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
	}
	reader := &stubLogReader{details: map[string]requestlog.Entry{"log-1": entry}}
	handler := NewRequestLogsAdminHandler(http.NotFoundHandler(), nil, nil, reader)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/logs/detail?id=log-1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("detail status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("detail Content-Type = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("detail Cache-Control = %q", got)
	}
	html := rec.Body.String()
	for _, want := range []string{
		`data-log-detail-content`,
		`POST /v1/chat/completions`,
		`req-abc123`,
		`portable`,
		`claude-sonnet`,
		`primary`,
		`backup`,
		`Serving`,
		`2-step fallback chain`,
		`Error</h3>`,
		`HTTP 502 Bad Gateway`,
		`SSE stream`,
		`Antigravity`,
		`125 ms latency`,
		`2.0 KB transferred`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("log detail fragment missing %q", want)
		}
	}
	if strings.Contains(html, `data-logs-page`) || strings.Contains(html, `<html`) {
		t.Fatal("log detail fragment rendered full page chrome")
	}

	for _, tc := range []struct {
		name   string
		method string
		target string
		want   int
		allow  string
	}{
		{name: "missing id", method: http.MethodGet, target: "/admin/logs/detail", want: http.StatusBadRequest},
		{name: "unknown id", method: http.MethodGet, target: "/admin/logs/detail?id=missing", want: http.StatusNotFound},
		{name: "write rejected", method: http.MethodPost, target: "/admin/logs/detail?id=log-1", want: http.StatusMethodNotAllowed, allow: "GET, HEAD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRecorder()
			handler.ServeHTTP(r, httptest.NewRequest(tc.method, tc.target, nil))
			if r.Code != tc.want {
				t.Fatalf("status = %d, want %d", r.Code, tc.want)
			}
			if tc.allow != "" && r.Header().Get("Allow") != tc.allow {
				t.Fatalf("Allow = %q, want %q", r.Header().Get("Allow"), tc.allow)
			}
		})
	}

	snapshotOnly := NewRequestLogsAdminHandler(http.NotFoundHandler(), nil, nil, snapshotOnlyLogReader{})
	rec = httptest.NewRecorder()
	snapshotOnly.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/logs/detail?id=log-1", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("reader without Get status = %d, want 404", rec.Code)
	}
}

func TestAdminLogsStreamEmitsUpdatesOnSubscriberSignal(t *testing.T) {
	updates := make(chan struct{}, 1)
	reader := &stubLogReader{
		subCh: updates,
		snapshot: requestlog.Snapshot{
			Version: 1,
			Entries: []requestlog.Entry{{
				ID:        "log-1",
				Timestamp: time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC),
				Model:     "first-model",
				Status:    requestlog.StatusSuccess,
			}},
			Stats: requestlog.Stats{Total: 1, Success: 1},
		},
	}
	handler := NewRequestLogsAdminHandler(http.NotFoundHandler(), nil, nil, reader)
	server := httptest.NewServer(handler)
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/admin/logs/stream?q=model", nil)
	if err != nil {
		t.Fatalf("build stream request: %v", err)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("stream Content-Type = %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("stream Cache-Control = %q", got)
	}
	if got := resp.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("stream X-Accel-Buffering = %q", got)
	}

	lines := make(chan string, 128)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 64*1024), 2*1024*1024)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	readUntil := func(needle string) string {
		t.Helper()
		deadline := time.After(3 * time.Second)
		var seen strings.Builder
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatalf("stream closed before %q; saw %q", needle, seen.String())
				}
				seen.WriteString(line)
				seen.WriteString("\n")
				if strings.Contains(line, needle) {
					return seen.String()
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %q in stream; saw %q", needle, seen.String())
			}
		}
	}

	initial := readUntil("first-model")
	if !strings.Contains(initial, "event: update") || !strings.Contains(initial, `"etag":"`) {
		t.Fatalf("initial SSE frame = %q", initial)
	}

	reader.snapshot = requestlog.Snapshot{
		Version: 2,
		Entries: []requestlog.Entry{{
			ID:        "log-2",
			Timestamp: time.Date(2026, 12, 18, 10, 0, 1, 0, time.UTC),
			Model:     "second-model",
			Status:    requestlog.StatusSuccess,
		}},
		Stats: requestlog.Stats{Total: 1, Success: 1},
	}
	updates <- struct{}{}
	updated := readUntil("second-model")
	if !strings.Contains(updated, "event: update") {
		t.Fatalf("updated SSE frame = %q", updated)
	}
}

func TestAdminLogsHistoryPageRendersPaginatedArchive(t *testing.T) {
	var captured requestlog.Filter
	reader := &stubLogReader{
		archiveGot: &captured,
		archive: requestlog.Snapshot{
			Entries: []requestlog.Entry{
				{
					ID:               "arch-3",
					Timestamp:        time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC),
					RequestID:        "req-arch-3",
					Model:            "portable",
					Protocol:         "openai",
					ProviderID:       "backup",
					ProviderProtocol: "anthropic",
					Status:           requestlog.StatusSuccess,
					StatusCode:       200,
				},
				{
					ID:               "arch-4",
					Timestamp:        time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC),
					RequestID:        "req-arch-4",
					Model:            "claude",
					Protocol:         "anthropic",
					ProviderID:       "backup",
					ProviderProtocol: "anthropic",
					Status:           requestlog.StatusSuccess,
					StatusCode:       200,
				},
			},
			Stats: requestlog.Stats{Total: 5, Success: 5, AvgDuration: 2 * time.Millisecond, TotalBytes: 100},
		},
	}
	handler := NewRequestLogsAdminHandler(
		http.NotFoundHandler(),
		func(context.Context) (domaincatalog.Snapshot, error) { return domaincatalog.Snapshot{}, nil },
		nil,
		reader,
	)

	request := httptest.NewRequest(http.MethodGet, "/admin/logs/history?q=portable&provider=backup&protocol=openai&status=success&limit=2&offset=2", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, request)
	if rec.Code != http.StatusOK {
		t.Fatalf("history status = %d, want 200", rec.Code)
	}
	if captured.Query != "portable" || captured.Provider != "backup" || captured.Protocol != "openai" || captured.Status != "success" || captured.Limit != 2 || captured.Offset != 2 {
		t.Fatalf("captured archive filter = %+v", captured)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("history Cache-Control = %q", got)
	}
	html := rec.Body.String()
	for _, want := range []string{
		`<html`,
		`data-logs-history`,
		`>Request History</h1>`,
		`History archive`,
		`SQLite archive · 5,000 latest`,
		`action="/admin/logs/history"`,
		`Showing 3–4 of 5`,
		`← Newer`,
		`Older →`,
		`offset=4`,
		`protocol=openai`,
		`provider=backup`,
		`q=portable`,
		`status=success`,
		`arch-3`,
		`portable`,
		`claude`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("history page missing %q", want)
		}
	}
	for _, unexpected := range []string{`data-logs-page`, `data-logs-autorefresh`, `data-logs-error`} {
		if strings.Contains(html, unexpected) {
			t.Errorf("history page unexpectedly rendered live-only marker %q", unexpected)
		}
	}

	invalidOffset := httptest.NewRequest(http.MethodGet, "/admin/logs/history?offset=-50", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, invalidOffset)
	if rec.Code != http.StatusOK || captured.Offset != 0 {
		t.Fatalf("negative offset = (status %d, offset %d)", rec.Code, captured.Offset)
	}

	reader.archiveErr = errors.New("db down")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/logs/history", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("archive failure status = %d, want 500", rec.Code)
	}

	unsupported := NewRequestLogsAdminHandler(http.NotFoundHandler(), nil, nil, snapshotOnlyLogReader{})
	rec = httptest.NewRecorder()
	unsupported.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/logs/history", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("unsupported archive status = %d, want 501", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/admin/logs/history", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST history = (%d, %q)", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestAdminLogsDetailFallsBackToArchive(t *testing.T) {
	reader := &stubLogReader{
		archiveDetails: map[string]requestlog.Entry{
			"old-log": {
				ID:         "old-log",
				Timestamp:  time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC),
				RequestID:  "req-old",
				Method:     http.MethodPost,
				Endpoint:   "/v1/messages",
				Protocol:   "anthropic",
				Model:      "claude-old",
				Status:     requestlog.StatusSuccess,
				StatusCode: 200,
			},
		},
	}
	handler := NewRequestLogsAdminHandler(http.NotFoundHandler(), nil, nil, reader)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/logs/detail?id=old-log", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("archived detail status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "claude-old") || !strings.Contains(rec.Body.String(), "req-old") {
		t.Fatalf("archived detail body = %s", rec.Body.String())
	}

	reader.archiveGetErr = errors.New("archive down")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/logs/detail?id=old-log", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("archive detail failure status = %d, want 500", rec.Code)
	}
}

func TestAdminLogsStreamRouteRejectsUnsupportedReadersAndMethods(t *testing.T) {
	handler := NewRequestLogsAdminHandler(http.NotFoundHandler(), nil, nil, snapshotOnlyLogReader{})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/logs/stream", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("non-subscriber stream status = %d, want 501", rec.Code)
	}

	reader := &stubLogReader{}
	handler = NewRequestLogsAdminHandler(http.NotFoundHandler(), nil, nil, reader)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/admin/logs/stream", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST stream status = %d, want 405", rec.Code)
	}
	if got := rec.Header().Get("Allow"); got != "GET" {
		t.Fatalf("POST stream Allow = %q", got)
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
	snapshot       requestlog.Snapshot
	got            *requestlog.Filter
	details        map[string]requestlog.Entry
	subCh          chan struct{}
	subStop        func()
	archive        requestlog.Snapshot
	archiveErr     error
	archiveGot     *requestlog.Filter
	archiveDetails map[string]requestlog.Entry
	archiveGetErr  error
}

func (s *stubLogReader) Snapshot(filter requestlog.Filter) requestlog.Snapshot {
	if s.got != nil {
		*s.got = filter
	}
	return s.snapshot
}

func (s *stubLogReader) Get(id string) (requestlog.Entry, bool) {
	entry, ok := s.details[id]
	return entry, ok
}

func (s *stubLogReader) Subscribe() (<-chan struct{}, func()) {
	if s.subCh == nil {
		return nil, func() {}
	}
	if s.subStop != nil {
		return s.subCh, s.subStop
	}
	return s.subCh, func() {}
}

func (s *stubLogReader) SnapshotArchived(_ context.Context, filter requestlog.Filter) (requestlog.Snapshot, error) {
	if s.archiveGot != nil {
		*s.archiveGot = filter
	}
	return s.archive, s.archiveErr
}

func (s *stubLogReader) GetArchived(_ context.Context, id string) (requestlog.Entry, bool, error) {
	if s.archiveGetErr != nil {
		return requestlog.Entry{}, false, s.archiveGetErr
	}
	entry, ok := s.archiveDetails[id]
	return entry, ok, nil
}

type snapshotOnlyLogReader struct{}

func (snapshotOnlyLogReader) Snapshot(requestlog.Filter) requestlog.Snapshot {
	return requestlog.Snapshot{}
}
