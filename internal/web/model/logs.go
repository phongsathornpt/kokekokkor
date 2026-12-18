package model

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
	Status      string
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
	return d.Status != "" && d.Status != "all"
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
