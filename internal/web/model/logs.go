package model

import (
	"net/url"
	"strconv"
	"strings"
)

// LogAttemptView is one resolved route target shown in the live log.
type LogAttemptView struct {
	ProviderID string
	Protocol   string
	Model      string
}

// LogEntryView is one row in the admin Live Logs page.
type LogEntryView struct {
	ID               string
	Timestamp        string
	Date             string
	Clock            string
	RequestID        string
	Method           string
	Endpoint         string
	Protocol         string
	Source           string
	Model            string
	Stream           bool
	Route            []LogAttemptView
	ProviderID       string
	ProviderProtocol string
	UpstreamModel    string
	Status           string
	StatusCode       int
	Duration         string
	DurationMS       int64
	Bytes            string
	Error            string
	Fallback         bool
}

// LogsData is the live request logs feature contract.
type LogsData struct {
	Query       string
	Provider    string
	Protocol    string
	Status      string
	Limit       int
	Offset      int
	History     bool
	Providers   []string
	Total       int
	Success     int
	Errors      int
	Pending     int
	Fallbacks   int
	SuccessRate string
	AvgLatency  string
	TotalBytes  string
	Entries     []LogEntryView
}

// Filtered reports whether any filter control is active.
func (d LogsData) Filtered() bool {
	if d.Query != "" {
		return true
	}
	if d.Provider != "" && d.Provider != "all" {
		return true
	}
	if d.Protocol != "" && d.Protocol != "all" {
		return true
	}
	return d.Status != "" && d.Status != "all"
}

// VisibleRoute returns the compact inline route prefix shown in a table row.
func (e LogEntryView) VisibleRoute() []LogAttemptView {
	const maxInlineAttempts = 2
	if len(e.Route) > maxInlineAttempts {
		return e.Route[:maxInlineAttempts]
	}
	return e.Route
}

// HiddenRouteCount returns how many route attempts are hidden behind the
// compact "+N more" affordance.
func (e LogEntryView) HiddenRouteCount() int {
	const maxInlineAttempts = 2
	if len(e.Route) > maxInlineAttempts {
		return len(e.Route) - maxInlineAttempts
	}
	return 0
}

// RouteChain renders the complete route plan for tooltips and screen readers.
func (e LogEntryView) RouteChain() string {
	if len(e.Route) == 0 {
		return ""
	}
	var b strings.Builder
	for index, attempt := range e.Route {
		if index > 0 {
			b.WriteString(" → ")
		}
		b.WriteString(attempt.ProviderID)
		if attempt.Protocol != "" {
			b.WriteString(" (")
			b.WriteString(attempt.Protocol)
			b.WriteString(")")
		}
		if attempt.Model != "" {
			b.WriteString(" · ")
			b.WriteString(attempt.Model)
		}
	}
	return b.String()
}

// LimitValue returns the form value backing the hidden row-limit field.
func (d LogsData) LimitValue() string {
	limit := d.Limit
	if limit <= 0 {
		limit = 100
	}
	return strconv.Itoa(limit)
}

// CanLoadMore reports whether the live buffer holds matching entries beyond
// the currently rendered page.
func (d LogsData) CanLoadMore() bool {
	if d.History {
		return false
	}
	limit := d.Limit
	if limit <= 0 {
		limit = 100
	}
	return limit < 500 && len(d.Entries) < d.Total
}

// FormAction returns the filter form target for the active log scope.
func (d LogsData) FormAction() string {
	if d.History {
		return "/admin/logs/history"
	}
	return "/admin/logs"
}

// ClearURL returns the filter-clear target for the active log scope.
func (d LogsData) ClearURL() string {
	return d.FormAction()
}

// RangeStart returns the one-based index of the first visible history row.
func (d LogsData) RangeStart() int {
	if len(d.Entries) == 0 {
		return 0
	}
	return d.Offset + 1
}

// RangeEnd returns the one-based index of the last visible history row.
func (d LogsData) RangeEnd() int {
	return d.Offset + len(d.Entries)
}

// HasNewer reports whether a previous history page exists.
func (d LogsData) HasNewer() bool {
	return d.Offset > 0
}

// HasOlder reports whether another history page exists after the current rows.
func (d LogsData) HasOlder() bool {
	return d.Offset+len(d.Entries) < d.Total
}

// PrevOffset returns the offset for the previous history page.
func (d LogsData) PrevOffset() int {
	limit := d.pageLimit()
	prev := d.Offset - limit
	if prev < 0 {
		return 0
	}
	return prev
}

// NextOffset returns the offset for the next history page.
func (d LogsData) NextOffset() int {
	if len(d.Entries) > 0 {
		return d.Offset + len(d.Entries)
	}
	return d.Offset + d.pageLimit()
}

func (d LogsData) pageLimit() int {
	if d.Limit > 0 {
		return d.Limit
	}
	return 100
}

// HistoryURL builds a paginated history URL that preserves active filters.
func (d LogsData) HistoryURL(offset int) string {
	values := url.Values{}
	if d.Query != "" {
		values.Set("q", d.Query)
	}
	if d.Provider != "" && d.Provider != "all" {
		values.Set("provider", d.Provider)
	}
	if d.Protocol != "" && d.Protocol != "all" {
		values.Set("protocol", d.Protocol)
	}
	if d.Status != "" && d.Status != "all" {
		values.Set("status", d.Status)
	}
	if d.pageLimit() != 100 {
		values.Set("limit", strconv.Itoa(d.pageLimit()))
	}
	if offset > 0 {
		values.Set("offset", strconv.Itoa(offset))
	}
	query := values.Encode()
	if query == "" {
		return "/admin/logs/history"
	}
	return "/admin/logs/history?" + query
}

// StatusLabel returns the human-readable request status.
func (e LogEntryView) StatusLabel() string {
	switch e.Status {
	case "success":
		return "Success"
	case "error":
		return "Error"
	case "pending":
		return "Pending"
	default:
		return e.Status
	}
}
