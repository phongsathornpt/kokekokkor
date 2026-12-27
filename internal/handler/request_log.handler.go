package handler

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/domain/requestlog"
)

// RequestLogSink receives live request-log entries; usecase.RequestLogService
// implements it and owns the bounded in-memory ring.
type RequestLogSink interface {
	Record(requestlog.Entry)
}

// RequestLogReader exposes filtered live request-log snapshots to the admin UI.
type RequestLogReader interface {
	Snapshot(requestlog.Filter) requestlog.Snapshot
}

// RequestLogEntryReader optionally exposes a single retained entry for the
// request detail drawer. RequestLogService implements it.
type RequestLogEntryReader interface {
	Get(string) (requestlog.Entry, bool)
}

// RequestLogSubscriber exposes coalescing change notifications for the SSE
// live fragment stream. RequestLogService implements it.
type RequestLogSubscriber interface {
	Subscribe() (<-chan struct{}, func())
}

// RequestLogArchiveReader exposes the persisted SQLite history for the admin
// history tab and detail lookups of older entries. RequestLogService
// implements it.
type RequestLogArchiveReader interface {
	SnapshotArchived(context.Context, requestlog.Filter) (requestlog.Snapshot, error)
	GetArchived(context.Context, string) (requestlog.Entry, bool, error)
}

type requestLogTraceKey struct{}

type requestLogTrace struct {
	mu      sync.Mutex
	entry   requestlog.Entry
	model   string
	hasPlan bool
	plan    provider.Plan
}

func cachedRequestModel(ctx context.Context) (string, bool) {
	trace, _ := ctx.Value(requestLogTraceKey{}).(*requestLogTrace)
	if trace == nil {
		return "", false
	}
	return trace.model, true
}

func cachedRoutePlan(ctx context.Context, protocol provider.Protocol, model string) (provider.Plan, bool) {
	trace, _ := ctx.Value(requestLogTraceKey{}).(*requestLogTrace)
	if trace == nil || !trace.hasPlan || trace.entry.Protocol != string(protocol) || trace.model != model {
		return provider.Plan{}, false
	}
	return trace.plan, true
}

func (t *requestLogTrace) noteProvider(target provider.Target) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entry.ProviderID = target.ID
	t.entry.ProviderProtocol = string(target.EffectiveProtocol())
}

func (t *requestLogTrace) snapshot() requestlog.Entry {
	if t == nil {
		return requestlog.Entry{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	entry := t.entry
	entry.Route = append([]requestlog.Attempt(nil), t.entry.Route...)
	return entry
}

// noteRequestLogTarget records the upstream target that actually executed the
// current attempt. The last attempt to reach an upstream wins, so fallback
// plans identify the provider that served (or finally failed) the request.
func noteRequestLogTarget(ctx context.Context, target provider.Target) {
	trace, _ := ctx.Value(requestLogTraceKey{}).(*requestLogTrace)
	if trace == nil {
		return
	}
	trace.noteProvider(target)
}

// WrapRequestLogging wraps a protocol handler with live request logging. It
// resolves the route plan for display, records a pending entry before the
// handler runs, updates the selected provider as upstream attempts execute,
// and stores the final status/latency when the response is committed.
func WrapRequestLogging(next http.Handler, protocol provider.Protocol, router provider.Router, sink RequestLogSink) http.Handler {
	if next == nil || sink == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now().UTC()
		model := requestLogModel(protocol, r)
		var route []requestlog.Attempt
		var resolvedPlan provider.Plan
		var hasPlan bool
		if router != nil {
			if plan, err := router.Resolve(r.Context(), provider.Request{Protocol: protocol, Model: model}); err == nil {
				resolvedPlan = plan
				hasPlan = true
				route = make([]requestlog.Attempt, 0, len(plan.Attempts))
				for _, attempt := range plan.Attempts {
					route = append(route, requestlog.Attempt{
						ProviderID: attempt.Target.ID,
						Protocol:   string(attempt.Target.EffectiveProtocol()),
						Model:      attempt.Model,
					})
				}
			}
		}
		id := formatRequestLogID(started.UnixNano(), requestLogSequence.Add(1))
		requestID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if requestID == "" {
			requestID = id
		}
		entry := requestlog.Entry{
			ID:         id,
			Timestamp:  started,
			RequestID:  requestID,
			Method:     r.Method,
			Endpoint:   r.URL.Path,
			Protocol:   string(protocol),
			Source:     requestLogSource(r),
			Model:      model,
			Stream:     isRequestLogStream(r),
			Route:      route,
			Status:     requestlog.StatusPending,
			StatusCode: 0,
		}
		trace := &requestLogTrace{
			entry:   entry,
			model:   model,
			hasPlan: hasPlan,
			plan:    resolvedPlan,
		}
		sink.Record(entry)

		rw := requestLogWriterPool.Get().(*requestLogResponseWriter)
		rw.ResponseWriter = w
		rw.status = 0
		rw.bytes = 0
		ctx := context.WithValue(r.Context(), requestLogTraceKey{}, trace)
		defer func() {
			recovered := recover()
			final := trace.snapshot()
			rawStatus := rw.status
			final.StatusCode = rw.statusCode()
			final.Duration = time.Since(started)
			final.Bytes = rw.bytes
			rw.ResponseWriter = nil
			requestLogWriterPool.Put(rw)
			if recovered != nil {
				if rawStatus == 0 {
					final.StatusCode = http.StatusInternalServerError
				}
				final.Status = requestlog.StatusError
				final.Error = "handler panic"
			} else {
				finalizeRequestLogEntry(&final)
			}
			sink.Record(final)
			if recovered != nil {
				panic(recovered)
			}
		}()
		next.ServeHTTP(rw, r.WithContext(ctx))
	})
}

var (
	requestLogSequence   atomic.Uint64
	requestLogWriterPool = sync.Pool{
		New: func() any {
			return &requestLogResponseWriter{}
		},
	}
)

func formatRequestLogID(ns int64, seq uint64) string {
	var buf [40]byte
	out := strconv.AppendInt(buf[:0], ns, 16)
	out = append(out, '-')
	out = strconv.AppendUint(out, seq, 16)
	return string(out)
}

func finalizeRequestLogEntry(entry *requestlog.Entry) {
	if entry.ProviderID == "" && len(entry.Route) > 0 {
		entry.ProviderID = entry.Route[0].ProviderID
		entry.ProviderProtocol = entry.Route[0].Protocol
	}
	if entry.UpstreamModel == "" && len(entry.Route) > 0 {
		selected := entry.Route[0]
		for _, attempt := range entry.Route {
			if attempt.ProviderID == entry.ProviderID {
				selected = attempt
			}
		}
		entry.UpstreamModel = selected.Model
	}
	if entry.StatusCode >= 400 {
		entry.Status = requestlog.StatusError
		if strings.TrimSpace(entry.Error) == "" {
			entry.Error = fmt.Sprintf("HTTP %d %s", entry.StatusCode, http.StatusText(entry.StatusCode))
		}
		return
	}
	entry.Status = requestlog.StatusSuccess
}

func requestLogModel(protocol provider.Protocol, r *http.Request) string {
	switch protocol {
	case provider.ProtocolAnthropic:
		return anthropicRequestModel(r)
	case provider.ProtocolGemini:
		return geminiRequestModel(r.URL.Path)
	default:
		return openaiRequestModel(r)
	}
}

func containsASCIIFold(s, lowerSubstr string) bool {
	if len(lowerSubstr) == 0 || len(s) < len(lowerSubstr) {
		return false
	}
	last := len(s) - len(lowerSubstr)
	for i := 0; i <= last; i++ {
		matched := true
		for j := 0; j < len(lowerSubstr); j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != lowerSubstr[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func requestLogSource(r *http.Request) string {
	ua := r.Header.Get("User-Agent")
	if ua == "" {
		return ""
	}
	switch {
	case containsASCIIFold(ua, "antigravity"):
		return "Antigravity"
	case containsASCIIFold(ua, "githubcopilot"):
		return "GitHub Copilot"
	case containsASCIIFold(ua, "kiro"):
		return "Kiro"
	default:
		return ""
	}
}

func isRequestLogStream(r *http.Request) bool {
	if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
		return true
	}
	if containsASCIIFold(r.Header.Get("Accept"), "text/event-stream") {
		return true
	}
	if r.URL.RawQuery == "" {
		return false
	}
	return strings.EqualFold(r.URL.Query().Get("alt"), "sse")
}

// requestLogResponseWriter captures status, byte count, and the first-byte
// time without breaking streaming Flush, WebSocket Hijack, or HTTP/2 Push.
type requestLogResponseWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *requestLogResponseWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *requestLogResponseWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(data)
	w.bytes += int64(n)
	return n, err
}

func (w *requestLogResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *requestLogResponseWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *requestLogResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("response writer does not support hijacking")
	}
	conn, readWriter, err := hijacker.Hijack()
	if err == nil && w.status == 0 {
		w.status = http.StatusSwitchingProtocols
	}
	return conn, readWriter, err
}

func (w *requestLogResponseWriter) Push(target string, opts *http.PushOptions) error {
	pusher, ok := w.ResponseWriter.(http.Pusher)
	if !ok {
		return http.ErrNotSupported
	}
	return pusher.Push(target, opts)
}

func (w *requestLogResponseWriter) statusCode() int {
	if w.status != 0 {
		return w.status
	}
	return http.StatusOK
}
