package handler

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/domain/requestlog"
)

func TestWrapRequestLoggingRecordsPendingAndFinalFallbackSelection(t *testing.T) {
	router := newRequestLogTestRouter(t)
	sink := &recordingRequestLogSink{}
	plan, err := router.Resolve(context.Background(), provider.Request{
		Protocol: provider.ProtocolOpenAI,
		Model:    "portable",
	})
	if err != nil || len(plan.Attempts) != 2 {
		t.Fatalf("resolve test route: plan=%+v err=%v", plan, err)
	}
	selected := plan.Attempts[1].Target

	var seenBody string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := openaiRequestModel(r); got != "portable" {
			t.Errorf("handler model = %q, want portable", got)
		}
		raw, _ := io.ReadAll(r.Body)
		seenBody = string(raw)
		noteRequestLogTarget(r.Context(), selected)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: hello\n\n")
		w.(http.Flusher).Flush()
	})

	wrapped := WrapRequestLogging(handler, provider.ProtocolOpenAI, router, sink)
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"portable","stream":true}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("User-Agent", "antigravity/1.0")
	request.Header.Set("X-Request-ID", "req-abc")
	recorder := httptest.NewRecorder()
	wrapped.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK || recorder.Body.String() != "data: hello\n\n" {
		t.Fatalf("response = (%d, %q)", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(seenBody, `"model":"portable"`) {
		t.Fatalf("handler body was not replayed intact: %q", seenBody)
	}

	entries := sink.snapshot()
	if len(entries) != 2 {
		t.Fatalf("recorded entries = %d, want pending + final: %+v", len(entries), entries)
	}
	pending := entries[0]
	if pending.Status != requestlog.StatusPending || pending.ID == "" || pending.Timestamp.IsZero() {
		t.Fatalf("pending entry = %+v", pending)
	}
	if pending.Model != "portable" || pending.Protocol != "openai" || pending.Endpoint != "/v1/chat/completions" {
		t.Fatalf("pending metadata = %+v", pending)
	}
	if pending.RequestID != "req-abc" || pending.Method != http.MethodPost || !pending.Stream || pending.Source != "Antigravity" {
		t.Fatalf("pending request metadata = %+v", pending)
	}
	if len(pending.Route) != 2 {
		t.Fatalf("pending route = %+v", pending.Route)
	}
	if pending.Route[0].ProviderID != "primary" || pending.Route[0].Protocol != "openai" || pending.Route[0].Model != "gpt-4o-mini" {
		t.Fatalf("route[0] = %+v", pending.Route[0])
	}
	if pending.Route[1].ProviderID != "backup" || pending.Route[1].Protocol != "anthropic" || pending.Route[1].Model != "claude-sonnet" {
		t.Fatalf("route[1] = %+v", pending.Route[1])
	}

	final := entries[1]
	if final.ID != pending.ID || final.RequestID != "req-abc" {
		t.Fatalf("final identity = %+v, pending = %+v", final, pending)
	}
	if final.Status != requestlog.StatusSuccess || final.StatusCode != http.StatusOK {
		t.Fatalf("final status = %+v", final)
	}
	if final.ProviderID != "backup" || final.ProviderProtocol != "anthropic" || final.UpstreamModel != "claude-sonnet" {
		t.Fatalf("final provider selection = %+v", final)
	}
	if final.Duration <= 0 || final.Bytes != int64(len("data: hello\n\n")) {
		t.Fatalf("final timing/bytes = %+v", final)
	}
}

func TestWrapRequestLoggingMarksUpstreamFailure(t *testing.T) {
	router := newRequestLogTestRouter(t)
	plan, err := router.Resolve(context.Background(), provider.Request{Protocol: provider.ProtocolOpenAI, Model: "portable"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	sink := &recordingRequestLogSink{}
	wrapped := WrapRequestLogging(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		noteRequestLogTarget(r.Context(), plan.Attempts[1].Target)
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}), provider.ProtocolOpenAI, router, sink)

	recorder := httptest.NewRecorder()
	wrapped.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"portable"}`)))
	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", recorder.Code)
	}
	entries := sink.snapshot()
	final := entries[len(entries)-1]
	if final.Status != requestlog.StatusError || final.StatusCode != http.StatusBadGateway {
		t.Fatalf("final = %+v", final)
	}
	if final.Error != "HTTP 502 Bad Gateway" || final.ProviderID != "backup" || final.ProviderProtocol != "anthropic" {
		t.Fatalf("final error/provider = %+v", final)
	}
}

func TestWrapRequestLoggingUsesDefaultsWithoutRoutePlan(t *testing.T) {
	sink := &recordingRequestLogSink{}
	wrapped := WrapRequestLogging(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}), provider.ProtocolOpenAI, nil, sink)

	recorder := httptest.NewRecorder()
	wrapped.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"missing"}`)))

	entries := sink.snapshot()
	final := entries[len(entries)-1]
	if len(final.Route) != 0 || final.ProviderID != "" || final.UpstreamModel != "" {
		t.Fatalf("no-route final = %+v", final)
	}
	if final.Status != requestlog.StatusError || final.StatusCode != http.StatusNotFound || final.Error != "HTTP 404 Not Found" {
		t.Fatalf("no-route status = %+v", final)
	}
}

func TestWrapRequestLoggingRecordsPanicWithoutLeakingMessage(t *testing.T) {
	sink := &recordingRequestLogSink{}
	wrapped := WrapRequestLogging(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("secret token abc")
	}), provider.ProtocolOpenAI, nil, sink)

	recorder := httptest.NewRecorder()
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		wrapped.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"x"}`)))
	}()
	if recovered == nil {
		t.Fatal("handler panic was swallowed")
	}
	entries := sink.snapshot()
	final := entries[len(entries)-1]
	if final.Status != requestlog.StatusError || final.StatusCode != http.StatusInternalServerError {
		t.Fatalf("panic final = %+v", final)
	}
	if final.Error != "handler panic" {
		t.Fatalf("panic error leaked internals: %q", final.Error)
	}
}

func TestWrapRequestLoggingExtractsProtocolModels(t *testing.T) {
	tests := []struct {
		name     string
		protocol provider.Protocol
		target   string
		body     string
		stream   bool
		want     string
	}{
		{
			name:     "anthropic",
			protocol: provider.ProtocolAnthropic,
			target:   "/v1/messages",
			body:     `{"model":"claude-sonnet-4","max_tokens":10,"messages":[]}`,
			want:     "claude-sonnet-4",
		},
		{
			name:     "gemini",
			protocol: provider.ProtocolGemini,
			target:   "/v1beta/models/gemini-2.5-pro:generateContent",
			body:     `{"contents":[]}`,
			want:     "gemini-2.5-pro",
		},
		{
			name:     "gemini stream",
			protocol: provider.ProtocolGemini,
			target:   "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
			body:     `{"contents":[]}`,
			stream:   true,
			want:     "gemini-2.5-pro",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sink := &recordingRequestLogSink{}
			wrapped := WrapRequestLogging(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "ok")
			}), tc.protocol, nil, sink)
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, tc.target, strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			wrapped.ServeHTTP(recorder, request)
			entries := sink.snapshot()
			final := entries[len(entries)-1]
			if final.Model != tc.want || final.Protocol != string(tc.protocol) || final.Stream != tc.stream {
				t.Fatalf("final = %+v", final)
			}
		})
	}
}

func TestRequestLogResponseWriterPreservesOptionalInterfaces(t *testing.T) {
	base := &optionalInterfaceWriter{header: make(http.Header)}
	wrapped := &requestLogResponseWriter{ResponseWriter: base}
	if _, err := wrapped.Write([]byte("abc")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if wrapped.statusCode() != http.StatusOK || wrapped.bytes != 3 {
		t.Fatalf("captured = (%d, %d)", wrapped.statusCode(), wrapped.bytes)
	}
	wrapped.Flush()
	if !base.flushed {
		t.Fatal("Flush was not forwarded")
	}
	if err := wrapped.Push("/asset", &http.PushOptions{Method: http.MethodGet}); err != nil || !base.pushed {
		t.Fatalf("Push = %v, pushed=%v", err, base.pushed)
	}
	if got := wrapped.Unwrap(); got != base {
		t.Fatalf("Unwrap = %v, want base", got)
	}
}

func TestRequestLogResponseWriterRejectsUnsupportedHijackAndPush(t *testing.T) {
	wrapped := &requestLogResponseWriter{ResponseWriter: httptest.NewRecorder()}
	if _, _, err := wrapped.Hijack(); err == nil {
		t.Fatal("Hijack on httptest.ResponseRecorder should fail")
	}
	if err := wrapped.Push("/asset", nil); !errors.Is(err, http.ErrNotSupported) {
		t.Fatalf("Push err = %v, want ErrNotSupported", err)
	}
	if _, ok := any(wrapped).(http.Hijacker); !ok {
		t.Fatal("wrapper must still satisfy http.Hijacker for WebSocket handlers")
	}
	if _, ok := any(wrapped).(http.Flusher); !ok {
		t.Fatal("wrapper must still satisfy http.Flusher for SSE handlers")
	}
}

func newRequestLogTestRouter(t *testing.T) *provider.Table {
	t.Helper()
	router, err := provider.NewProtocolTable(
		[]provider.Target{
			{ID: "primary", Protocol: provider.ProtocolOpenAI, BaseURL: "https://primary.example"},
			{ID: "backup", Protocol: provider.ProtocolAnthropic, BaseURL: "https://backup.example"},
		},
		map[provider.Protocol]string{
			provider.ProtocolOpenAI:    "primary",
			provider.ProtocolAnthropic: "backup",
		},
		map[string][]provider.RouteTarget{
			"portable": {
				{ProviderID: "primary", Model: "gpt-4o-mini"},
				{ProviderID: "backup", Model: "claude-sonnet"},
			},
		},
	)
	if err != nil {
		t.Fatalf("build router: %v", err)
	}
	return router
}

type recordingRequestLogSink struct {
	mu      sync.Mutex
	entries []requestlog.Entry
}

func (s *recordingRequestLogSink) Record(entry requestlog.Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry.Route = append([]requestlog.Attempt(nil), entry.Route...)
	s.entries = append(s.entries, entry)
}

func (s *recordingRequestLogSink) snapshot() []requestlog.Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]requestlog.Entry, len(s.entries))
	copy(out, s.entries)
	return out
}

type optionalInterfaceWriter struct {
	header  http.Header
	flushed bool
	pushed  bool
}

func (w *optionalInterfaceWriter) Header() http.Header         { return w.header }
func (w *optionalInterfaceWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w *optionalInterfaceWriter) WriteHeader(int)             {}
func (w *optionalInterfaceWriter) Flush()                      { w.flushed = true }
func (w *optionalInterfaceWriter) Push(string, *http.PushOptions) error {
	w.pushed = true
	return nil
}
func (w *optionalInterfaceWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, errors.New("not supported")
}
