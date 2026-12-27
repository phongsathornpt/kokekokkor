package usecase

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/requestlog"
)

const (
	defaultRequestLogCapacity = 500
	defaultRequestLogLimit    = 100
	maxRequestLogLimit        = 500
)

const (
	requestLogArchiveQueueSize  = 1024
	requestLogArchiveWriteLimit = 3 * time.Second
	requestLogArchiveCloseLimit = 10 * time.Second
	maxRequestLogSubscribers    = 32
)

// RequestLogArchive persists request log entries beyond the live ring and
// serves historical pages. repository.Store implements it.
type RequestLogArchive interface {
	SaveRequestLog(context.Context, requestlog.Entry) error
	LoadRequestLogs(context.Context) ([]requestlog.Entry, error)
	LoadRequestLog(context.Context, string) (requestlog.Entry, bool, error)
}

// RequestLogService owns the bounded in-memory live request log ring and an
// optional asynchronous SQLite archive. It is safe for concurrent gateway and
// admin reads/writes.
type RequestLogService struct {
	mu          sync.RWMutex
	capacity    int
	ring        []requestlog.Entry
	head        int // index of the oldest entry when count == capacity, or next write slot
	count       int
	byID        map[string]int
	seq         uint64
	version     uint64
	nextSub     uint64
	subscribers map[uint64]chan struct{}
	archive     RequestLogArchive
	archiveCh   chan requestlog.Entry
	archiveWg   sync.WaitGroup
	closeOnce   sync.Once
}

// NewRequestLogService creates the live request log service. The optional
// capacity defaults to 500 entries.
func NewRequestLogService(capacity ...int) *RequestLogService {
	limit := defaultRequestLogCapacity
	if len(capacity) > 0 && capacity[0] > 0 {
		limit = capacity[0]
	}
	return &RequestLogService{
		capacity: limit,
		ring:     make([]requestlog.Entry, limit),
		byID:     make(map[string]int),
	}
}

// NewArchivedRequestLogService creates a live request log service backed by an
// asynchronous persistent archive. A nil archive keeps the in-memory behavior.
func NewArchivedRequestLogService(archive RequestLogArchive, capacity ...int) *RequestLogService {
	service := NewRequestLogService(capacity...)
	if archive == nil {
		return service
	}
	service.archive = archive
	service.archiveCh = make(chan requestlog.Entry, requestLogArchiveQueueSize)
	service.archiveWg.Add(1)
	go service.archiveLoop(service.archiveCh)
	return service
}

func (s *RequestLogService) archiveLoop(ch <-chan requestlog.Entry) {
	defer s.archiveWg.Done()
	for entry := range ch {
		ctx, cancel := context.WithTimeout(context.Background(), requestLogArchiveWriteLimit)
		_ = s.archive.SaveRequestLog(ctx, entry)
		cancel()
	}
}

// CloseSubscribers closes all active live-stream subscriber channels so SSE
// handlers exit promptly during HTTP server shutdown.
func (s *RequestLogService) CloseSubscribers() {
	if s == nil {
		return
	}
	s.mu.Lock()
	for id, ch := range s.subscribers {
		delete(s.subscribers, id)
		close(ch)
	}
	s.mu.Unlock()
}

// Close flushes queued archive writes (up to requestLogArchiveCloseLimit) and
// stops the background writer. It is safe to call multiple times and on a nil
// service.
func (s *RequestLogService) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.CloseSubscribers()
		s.mu.Lock()
		ch := s.archiveCh
		s.archiveCh = nil
		s.mu.Unlock()
		if ch != nil {
			close(ch)
			done := make(chan struct{})
			go func() {
				s.archiveWg.Wait()
				close(done)
			}()
			timer := time.NewTimer(requestLogArchiveCloseLimit)
			defer timer.Stop()
			select {
			case <-done:
			case <-timer.C:
			}
		}
	})
	return nil
}

// Record inserts a new pending entry or updates an existing entry by ID. An
// empty ID and missing timestamp are filled for direct callers; handler
// instrumentation supplies both so pending and completed snapshots correlate.
func (s *RequestLogService) Record(entry requestlog.Entry) {
	if s == nil {
		return
	}
	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now().UTC()
	} else {
		entry.Timestamp = entry.Timestamp.UTC()
	}
	entry.Route = append([]requestlog.Attempt(nil), entry.Route...)
	if entry.Status == "" {
		entry.Status = requestlog.StatusPending
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.version++
	if entry.ID == "" {
		s.seq++
		entry.ID = fmt.Sprintf("log-%d", s.seq)
	}
	if slot, exists := s.byID[entry.ID]; exists {
		s.ring[slot] = entry
	} else {
		if s.count == s.capacity {
			evicted := s.ring[s.head].ID
			delete(s.byID, evicted)
			s.ring[s.head] = entry
			s.byID[entry.ID] = s.head
			s.head = (s.head + 1) % s.capacity
		} else {
			slot = (s.head + s.count) % s.capacity
			s.ring[slot] = entry
			s.byID[entry.ID] = slot
			s.count++
		}
	}
	if s.archiveCh != nil {
		// entry.Route was already cloned above and is never mutated after
		// entering the ring, so archiveLoop can safely share the slice.
		select {
		case s.archiveCh <- entry:
		default:
		}
	}
	s.notifyLocked()
}

// Subscribe registers a coalescing notification channel that receives a
// signal after each recorded or updated entry. Cancel removes the subscriber
// and closes the channel.
func (s *RequestLogService) Subscribe() (<-chan struct{}, func()) {
	if s == nil {
		ch := make(chan struct{})
		close(ch)
		return ch, func() {}
	}
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	if s.subscribers == nil {
		s.subscribers = make(map[uint64]chan struct{})
	}
	if len(s.subscribers) >= maxRequestLogSubscribers {
		s.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
	s.nextSub++
	id := s.nextSub
	s.subscribers[id] = ch
	s.mu.Unlock()
	var once sync.Once
	cancel := func() {
		once.Do(func() {
			s.mu.Lock()
			if existing, ok := s.subscribers[id]; ok {
				delete(s.subscribers, id)
				close(existing)
			}
			s.mu.Unlock()
		})
	}
	return ch, cancel
}

func (s *RequestLogService) notifyLocked() {
	for _, ch := range s.subscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Snapshot returns a filtered copy of the retained entries (newest first),
// aggregate stats for all matching entries, and provider filter options
// collected from the whole buffer.
func (s *RequestLogService) Snapshot(filter requestlog.Filter) requestlog.Snapshot {
	if s == nil {
		return requestlog.Snapshot{}
	}
	s.mu.RLock()
	version := s.version
	entries := make([]requestlog.Entry, s.count)
	for i := 0; i < s.count; i++ {
		idx := (s.head + s.count - 1 - i) % s.capacity
		entries[i] = cloneEntry(s.ring[idx])
	}
	s.mu.RUnlock()
	return snapshotFromEntries(entries, filter, version)
}

// SnapshotArchived returns a paginated view over the persisted SQLite archive.
// It requires a configured archive and keeps the same filtering and aggregate
// statistics semantics as the live ring.
func (s *RequestLogService) SnapshotArchived(ctx context.Context, filter requestlog.Filter) (requestlog.Snapshot, error) {
	if s == nil || s.archive == nil {
		return requestlog.Snapshot{}, fmt.Errorf("request log archive is not configured")
	}
	entries, err := s.archive.LoadRequestLogs(ctx)
	if err != nil {
		return requestlog.Snapshot{}, fmt.Errorf("load archived request logs: %w", err)
	}
	return snapshotFromEntries(entries, filter, 0), nil
}

// GetArchived loads one persisted entry by ID for the detail drawer.
func (s *RequestLogService) GetArchived(ctx context.Context, id string) (requestlog.Entry, bool, error) {
	if s == nil || s.archive == nil || id == "" {
		return requestlog.Entry{}, false, nil
	}
	entry, found, err := s.archive.LoadRequestLog(ctx, id)
	if err != nil {
		return requestlog.Entry{}, false, fmt.Errorf("load archived request log: %w", err)
	}
	if !found {
		return requestlog.Entry{}, false, nil
	}
	return cloneEntry(entry), true, nil
}

func snapshotFromEntries(entries []requestlog.Entry, filter requestlog.Filter, version uint64) requestlog.Snapshot {
	filter = normalizeFilter(filter)
	limit := filter.Limit
	if limit <= 0 {
		limit = defaultRequestLogLimit
	}
	if limit > maxRequestLogLimit {
		limit = maxRequestLogLimit
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	providers := make(map[string]struct{})
	for _, entry := range entries {
		if entry.ProviderID != "" {
			providers[entry.ProviderID] = struct{}{}
		}
		for _, attempt := range entry.Route {
			if attempt.ProviderID != "" {
				providers[attempt.ProviderID] = struct{}{}
			}
		}
	}
	providerList := make([]string, 0, len(providers))
	for provider := range providers {
		providerList = append(providerList, provider)
	}
	sort.Strings(providerList)

	result := requestlog.Snapshot{Providers: providerList, Version: version}
	var durationTotal time.Duration
	var durationCount int
	matched := 0
	for _, entry := range entries {
		if !matchesNormalizedFilter(entry, filter) {
			continue
		}
		result.Stats.Total++
		switch entry.Status {
		case requestlog.StatusSuccess:
			result.Stats.Success++
		case requestlog.StatusError:
			result.Stats.Error++
		default:
			result.Stats.Pending++
		}
		if len(entry.Route) > 1 {
			result.Stats.Fallbacks++
		}
		result.Stats.TotalBytes += entry.Bytes
		if entry.Duration > 0 {
			durationTotal += entry.Duration
			durationCount++
		}
		if matched < offset {
			matched++
			continue
		}
		matched++
		if len(result.Entries) < limit {
			result.Entries = append(result.Entries, entry)
		}
	}
	if durationCount > 0 {
		result.Stats.AvgDuration = durationTotal / time.Duration(durationCount)
	}
	return result
}

// Get returns one retained log entry by ID so the admin detail drawer can
// inspect a row without embedding its full payload in the table markup.
func (s *RequestLogService) Get(id string) (requestlog.Entry, bool) {
	if s == nil || id == "" {
		return requestlog.Entry{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if slot, ok := s.byID[id]; ok {
		return cloneEntry(s.ring[slot]), true
	}
	return requestlog.Entry{}, false
}

func cloneEntry(entry requestlog.Entry) requestlog.Entry {
	entry.Route = append([]requestlog.Attempt(nil), entry.Route...)
	return entry
}

func normalizeFilter(filter requestlog.Filter) requestlog.Filter {
	filter.Status = strings.ToLower(strings.TrimSpace(filter.Status))
	if filter.Status == "all" {
		filter.Status = ""
	}
	filter.Protocol = strings.ToLower(strings.TrimSpace(filter.Protocol))
	if filter.Protocol == "all" {
		filter.Protocol = ""
	}
	filter.Provider = strings.TrimSpace(filter.Provider)
	if filter.Provider == "all" {
		filter.Provider = ""
	}
	filter.Query = strings.ToLower(strings.TrimSpace(filter.Query))
	return filter
}

func containsFold(s, lowerSubstr string) bool {
	if lowerSubstr == "" || len(s) < len(lowerSubstr) {
		return false
	}
	return strings.Contains(strings.ToLower(s), lowerSubstr)
}

func matchesFilter(entry requestlog.Entry, filter requestlog.Filter) bool {
	return matchesNormalizedFilter(entry, normalizeFilter(filter))
}

func matchesNormalizedFilter(entry requestlog.Entry, filter requestlog.Filter) bool {
	if filter.Status != "" && !strings.EqualFold(entry.Status, filter.Status) {
		return false
	}
	if filter.Protocol != "" {
		matched := strings.EqualFold(entry.Protocol, filter.Protocol)
		if !matched {
			for _, attempt := range entry.Route {
				if strings.EqualFold(attempt.Protocol, filter.Protocol) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return false
		}
	}
	if filter.Provider != "" {
		if entry.ProviderID != filter.Provider {
			matched := false
			for _, attempt := range entry.Route {
				if attempt.ProviderID == filter.Provider {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
	}
	if filter.Query == "" {
		return true
	}
	if containsFold(entry.RequestID, filter.Query) ||
		containsFold(entry.Method, filter.Query) ||
		containsFold(entry.Endpoint, filter.Query) ||
		containsFold(entry.Protocol, filter.Query) ||
		containsFold(entry.Source, filter.Query) ||
		containsFold(entry.Model, filter.Query) ||
		containsFold(entry.ProviderID, filter.Query) ||
		containsFold(entry.ProviderProtocol, filter.Query) ||
		containsFold(entry.UpstreamModel, filter.Query) ||
		containsFold(entry.Status, filter.Query) ||
		containsFold(entry.Error, filter.Query) {
		return true
	}
	for _, attempt := range entry.Route {
		if containsFold(attempt.ProviderID, filter.Query) ||
			containsFold(attempt.Protocol, filter.Query) ||
			containsFold(attempt.Model, filter.Query) {
			return true
		}
	}
	return false
}
