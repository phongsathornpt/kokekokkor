// Package requestlog defines the pure domain model for the admin live request
// log: every routed gateway attempt, its requested model, resolved route plan,
// and selected upstream provider.
package requestlog

import "time"

// Entry status values for the live request log.
const (
	StatusPending = "pending"
	StatusSuccess = "success"
	StatusError   = "error"
)

// Attempt is one resolved target in a request route plan.
type Attempt struct {
	ProviderID string
	Protocol   string
	Model      string
}

// Entry captures the observable routing metadata of one gateway request. It
// deliberately never stores request/response bodies, credentials, or headers.
type Entry struct {
	ID               string
	Timestamp        time.Time
	RequestID        string
	Method           string
	Endpoint         string
	Protocol         string
	Source           string
	Model            string
	Stream           bool
	Route            []Attempt
	ProviderID       string
	ProviderProtocol string
	UpstreamModel    string
	Status           string
	StatusCode       int
	Duration         time.Duration
	Bytes            int64
	Error            string
}

// Filter narrows the live log query. Empty fields match everything.
type Filter struct {
	Query    string
	Provider string
	Protocol string
	Status   string
	Limit    int
	Offset   int
}

// Stats summarizes the entries matching a filter (before the display limit).
type Stats struct {
	Total       int
	Success     int
	Error       int
	Pending     int
	Fallbacks   int
	AvgDuration time.Duration
	TotalBytes  int64
}

// Snapshot is the admin-page view of the ring buffer: newest entries first,
// aggregate stats, and distinct provider IDs for the filter menu.
type Snapshot struct {
	Entries   []Entry
	Stats     Stats
	Providers []string
	Version   uint64
}
