package model

import (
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

// CanLoadMore reports whether the buffer holds matching entries beyond the
// currently rendered page.
func (d LogsData) CanLoadMore() bool {
	limit := d.Limit
	if limit <= 0 {
		limit = 100
	}
	return limit < 500 && len(d.Entries) < d.Total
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
