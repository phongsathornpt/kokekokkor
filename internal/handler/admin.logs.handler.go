package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/requestlog"
	"github.com/phongsathornpt/kokekokkor/internal/web"
	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

const defaultAdminLogLimit = 100

type requestLogsAdminHandler struct {
	fallback     http.Handler
	loadSnapshot func(context.Context) (domaincatalog.Snapshot, error)
	mitmStatus   func(context.Context) *domainmitm.Status
	logs         RequestLogReader
}

// NewRequestLogsAdminHandler serves the admin Live Logs page and its polling
// fragment while delegating every other /admin path to fallback.
func NewRequestLogsAdminHandler(
	fallback http.Handler,
	loadSnapshot func(context.Context) (domaincatalog.Snapshot, error),
	mitmStatus func(context.Context) *domainmitm.Status,
	logs RequestLogReader,
) http.Handler {
	return &requestLogsAdminHandler{
		fallback:     fallback,
		loadSnapshot: loadSnapshot,
		mitmStatus:   mitmStatus,
		logs:         logs,
	}
}

func (h *requestLogsAdminHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/admin/logs":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.renderLogs(w, r, false)
		return
	case "/admin/logs/history":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.renderHistory(w, r)
		return
	case "/admin/logs/live":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.renderLogs(w, r, true)
		return
	case "/admin/logs/detail":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.renderLogDetail(w, r)
		return
	case "/admin/logs/stream":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.renderLogsStream(w, r)
		return
	}
	if h.fallback != nil {
		h.fallback.ServeHTTP(w, r)
		return
	}
	http.NotFound(w, r)
}

func (h *requestLogsAdminHandler) renderLogs(w http.ResponseWriter, r *http.Request, live bool) {
	ctx := r.Context()
	var snapshot domaincatalog.Snapshot
	var mitmStatus *domainmitm.Status
	if !live {
		if h.loadSnapshot != nil {
			loaded, err := h.loadSnapshot(ctx)
			if err != nil {
				http.Error(w, "admin state unavailable", http.StatusInternalServerError)
				return
			}
			snapshot = loaded
		}
		if h.mitmStatus != nil {
			mitmStatus = h.mitmStatus(ctx)
		}
	}
	filter := parseAdminLogFilter(r)
	var logsSnapshot requestlog.Snapshot
	if h.logs != nil {
		logsSnapshot = h.logs.Snapshot(filter)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if live {
		etag := logsLiveETag(logsSnapshot.Version, filter)
		w.Header().Set("ETag", etag)
		if logsETagMatches(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		data := buildAdminLogsData(filter, logsSnapshot, domaincatalog.Snapshot{})
		_ = web.AdminLogsLive(data).Render(ctx, w)
		return
	}
	data := buildAdminLogsData(filter, logsSnapshot, snapshot)
	chrome := buildChrome("logs", AdminCSRFToken(ctx), snapshot, mitmStatus)
	_ = web.AdminLogs(chrome, data).Render(ctx, w)
}

func (h *requestLogsAdminHandler) renderHistory(w http.ResponseWriter, r *http.Request) {
	reader, ok := h.logs.(RequestLogArchiveReader)
	if !ok {
		http.Error(w, "log archive unavailable", http.StatusNotImplemented)
		return
	}
	ctx := r.Context()
	var snapshot domaincatalog.Snapshot
	if h.loadSnapshot != nil {
		loaded, err := h.loadSnapshot(ctx)
		if err != nil {
			http.Error(w, "admin state unavailable", http.StatusInternalServerError)
			return
		}
		snapshot = loaded
	}
	var mitmStatus *domainmitm.Status
	if h.mitmStatus != nil {
		mitmStatus = h.mitmStatus(ctx)
	}
	filter := parseAdminLogFilter(r)
	filter.Offset = parseAdminLogOffset(r)
	archived, err := reader.SnapshotArchived(ctx, filter)
	if err != nil {
		http.Error(w, "request log archive unavailable", http.StatusInternalServerError)
		return
	}
	data := buildAdminLogsData(filter, archived, snapshot)
	data.History = true
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	chrome := buildChrome("logs", AdminCSRFToken(ctx), snapshot, mitmStatus)
	_ = web.AdminLogs(chrome, data).Render(ctx, w)
}

func parseAdminLogOffset(r *http.Request) int {
	raw := strings.TrimSpace(r.URL.Query().Get("offset"))
	if raw == "" {
		return 0
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed < 0 {
		return 0
	}
	if parsed > 100000 {
		return 100000
	}
	return parsed
}

func (h *requestLogsAdminHandler) renderLogDetail(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		http.Error(w, "missing request id", http.StatusBadRequest)
		return
	}
	reader, ok := h.logs.(RequestLogEntryReader)
	if !ok {
		http.NotFound(w, r)
		return
	}
	entry, found := reader.Get(id)
	if !found {
		if archive, ok := h.logs.(RequestLogArchiveReader); ok {
			archived, archiveFound, archiveErr := archive.GetArchived(r.Context(), id)
			if archiveErr != nil {
				http.Error(w, "request log archive unavailable", http.StatusInternalServerError)
				return
			}
			entry, found = archived, archiveFound
		}
	}
	if !found {
		http.Error(w, "request log entry not found", http.StatusNotFound)
		return
	}
	view := logEntryView(entry)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = web.AdminLogDetail(view).Render(r.Context(), w)
}

func (h *requestLogsAdminHandler) renderLogsStream(w http.ResponseWriter, r *http.Request) {
	subscriber, ok := h.logs.(RequestLogSubscriber)
	if !ok {
		http.Error(w, "live stream unavailable", http.StatusNotImplemented)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	filter := parseAdminLogFilter(r)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	updates, cancel := subscriber.Subscribe()
	defer cancel()
	ctx := r.Context()
	var lastETag string
	sendUpdate := func() bool {
		var snapshot requestlog.Snapshot
		if h.logs != nil {
			snapshot = h.logs.Snapshot(filter)
		}
		etag := logsLiveETag(snapshot.Version, filter)
		if etag == lastETag {
			return true
		}
		data := buildAdminLogsData(filter, snapshot, domaincatalog.Snapshot{})
		var rendered bytes.Buffer
		if err := web.AdminLogsLive(data).Render(ctx, &rendered); err != nil {
			return false
		}
		payload, err := json.Marshal(map[string]string{
			"etag": etag,
			"html": rendered.String(),
		})
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: update\ndata: %s\n\n", payload); err != nil {
			return false
		}
		flusher.Flush()
		lastETag = etag
		return true
	}

	if !sendUpdate() {
		return
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case _, open := <-updates:
			if !open {
				return
			}
			if !sendUpdate() {
				return
			}
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func logsLiveETag(version uint64, filter requestlog.Filter) string {
	hash := fnv.New64a()
	_, _ = fmt.Fprintf(hash, "%d|%s|%s|%s|%s|%d", version, filter.Query, filter.Provider, filter.Protocol, filter.Status, filter.Limit)
	return fmt.Sprintf(`"%x"`, hash.Sum64())
}

func logsETagMatches(header, etag string) bool {
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || candidate == etag {
			return true
		}
	}
	return false
}

func parseAdminLogFilter(r *http.Request) requestlog.Filter {
	query := r.URL.Query()
	filter := requestlog.Filter{
		Query:    strings.TrimSpace(query.Get("q")),
		Provider: strings.TrimSpace(query.Get("provider")),
		Protocol: strings.TrimSpace(query.Get("protocol")),
		Status:   strings.ToLower(strings.TrimSpace(query.Get("status"))),
		Limit:    defaultAdminLogLimit,
	}
	if filter.Provider == "all" {
		filter.Provider = ""
	}
	if filter.Protocol == "all" {
		filter.Protocol = ""
	}
	if filter.Status == "all" {
		filter.Status = ""
	}
	if rawLimit := strings.TrimSpace(query.Get("limit")); rawLimit != "" {
		if parsed, err := strconv.Atoi(rawLimit); err == nil && parsed > 0 {
			if parsed > 500 {
				parsed = 500
			}
			filter.Limit = parsed
		}
	}
	return filter
}

func buildAdminLogsData(filter requestlog.Filter, snapshot requestlog.Snapshot, catalog domaincatalog.Snapshot) model.LogsData {
	data := model.LogsData{
		Query:       filter.Query,
		Provider:    filter.Provider,
		Protocol:    filter.Protocol,
		Status:      filter.Status,
		Limit:       filter.Limit,
		Offset:      filter.Offset,
		Providers:   mergeLogProviders(snapshot.Providers, catalog),
		Total:       snapshot.Stats.Total,
		Success:     snapshot.Stats.Success,
		Errors:      snapshot.Stats.Error,
		Pending:     snapshot.Stats.Pending,
		Fallbacks:   snapshot.Stats.Fallbacks,
		SuccessRate: "—",
		AvgLatency:  "—",
		TotalBytes:  formatLogBytes(snapshot.Stats.TotalBytes),
		Entries:     make([]model.LogEntryView, 0, len(snapshot.Entries)),
	}
	if snapshot.Stats.Total > 0 {
		rate := math.Round(float64(snapshot.Stats.Success) / float64(snapshot.Stats.Total) * 100)
		data.SuccessRate = fmt.Sprintf("%d%%", int(rate))
	}
	if snapshot.Stats.AvgDuration > 0 {
		data.AvgLatency = formatLogDuration(snapshot.Stats.AvgDuration)
	}
	for _, entry := range snapshot.Entries {
		data.Entries = append(data.Entries, logEntryView(entry))
	}
	return data
}

func logEntryView(entry requestlog.Entry) model.LogEntryView {
	view := model.LogEntryView{
		ID:               entry.ID,
		Timestamp:        entry.Timestamp.Local().Format("2006-01-02 15:04:05"),
		Date:             entry.Timestamp.Local().Format("2006-01-02"),
		Clock:            entry.Timestamp.Local().Format("15:04:05"),
		RequestID:        entry.RequestID,
		Method:           entry.Method,
		Endpoint:         entry.Endpoint,
		Protocol:         entry.Protocol,
		Source:           entry.Source,
		Model:            entry.Model,
		Stream:           entry.Stream,
		ProviderID:       entry.ProviderID,
		ProviderProtocol: entry.ProviderProtocol,
		UpstreamModel:    entry.UpstreamModel,
		Status:           entry.Status,
		StatusCode:       entry.StatusCode,
		Duration:         formatLogDuration(entry.Duration),
		DurationMS:       entry.Duration.Milliseconds(),
		Bytes:            formatLogBytes(entry.Bytes),
		Error:            entry.Error,
		Fallback:         len(entry.Route) > 1,
	}
	if view.Model == "" {
		view.Model = "—"
	}
	for _, attempt := range entry.Route {
		view.Route = append(view.Route, model.LogAttemptView{
			ProviderID: attempt.ProviderID,
			Protocol:   attempt.Protocol,
			Model:      attempt.Model,
		})
	}
	return view
}

func mergeLogProviders(logProviders []string, catalog domaincatalog.Snapshot) []string {
	seen := make(map[string]struct{}, len(logProviders)+len(catalog.Providers))
	for _, providerID := range logProviders {
		if providerID != "" {
			seen[providerID] = struct{}{}
		}
	}
	for _, provider := range catalog.Providers {
		if provider.ID != "" {
			seen[provider.ID] = struct{}{}
		}
	}
	providers := make([]string, 0, len(seen))
	for providerID := range seen {
		providers = append(providers, providerID)
	}
	sort.Strings(providers)
	return providers
}

func formatLogDuration(duration time.Duration) string {
	if duration <= 0 {
		return "—"
	}
	if duration < time.Millisecond {
		return fmt.Sprintf("%d µs", duration.Microseconds())
	}
	if duration < time.Second {
		return fmt.Sprintf("%d ms", duration.Milliseconds())
	}
	return fmt.Sprintf("%.2f s", duration.Seconds())
}

func formatLogBytes(bytes int64) string {
	if bytes <= 0 {
		return "0 B"
	}
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}
