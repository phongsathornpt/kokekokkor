package dto

import "time"

// CLIOverview summarizes live gateway state for the Bubble Tea TUI and
// loopback `tui --attach` API.
type CLIOverview struct {
	Version        string `json:"version"`
	Commit         string `json:"commit,omitempty"`
	ListenAddr     string `json:"listen_addr"`
	Ready          bool   `json:"ready"`
	UptimeSeconds  int64  `json:"uptime_seconds"`
	TotalRequests  int    `json:"total_requests"`
	SuccessCount   int    `json:"success_count"`
	ErrorCount     int    `json:"error_count"`
	PendingCount   int    `json:"pending_count"`
	AvgDurationMS  int64  `json:"avg_duration_ms"`
	TotalBytes     int64  `json:"total_bytes"`
	ProviderCount  int    `json:"provider_count"`
	RouteCount     int    `json:"route_count"`
	MITMConfigured bool   `json:"mitm_configured"`
	MITMRunning    bool   `json:"mitm_running"`
	MITMCertTrust  bool   `json:"mitm_cert_trusted"`
}

// CLIProvider represents a provider row in the TUI.
type CLIProvider struct {
	ID                 string `json:"id"`
	Protocol           string `json:"protocol"`
	BaseURL            string `json:"base_url"`
	Enabled            bool   `json:"enabled"`
	HasAPIKey          bool   `json:"has_api_key"`
	OAuthAvailable     bool   `json:"oauth_available"`
	OAuthConnected     bool   `json:"oauth_connected"`
	OAuthEmail         string `json:"oauth_email,omitempty"`
	Editable           bool   `json:"editable"`
	CredentialEditable bool   `json:"credential_editable"`
}

// CLIProviderToggleInput enables or disables a provider.
type CLIProviderToggleInput struct {
	ProviderID string `json:"provider_id"`
	Enabled    bool   `json:"enabled"`
}

// CLIAPIKeyInput updates or deletes a provider API key.
type CLIAPIKeyInput struct {
	ProviderID string `json:"provider_id"`
	APIKey     string `json:"api_key"`
}

// CLIDefaultRoute maps a protocol to its default provider ID.
type CLIDefaultRoute struct {
	Protocol   string `json:"protocol"`
	ProviderID string `json:"provider_id"`
}

// CLIRoute represents a model route and its ordered target list.
type CLIRoute struct {
	Model      string `json:"model"`
	TargetSpec string `json:"target_spec"`
	Editable   bool   `json:"editable"`
}

// CLIRoutesResponse returns protocol defaults and model routes.
type CLIRoutesResponse struct {
	Editable bool              `json:"editable"`
	Defaults []CLIDefaultRoute `json:"defaults"`
	Routes   []CLIRoute        `json:"routes"`
}

// CLIRouteInput updates a model route using the comma-separated target spec
// syntax ("provider[:model], provider2[:model2]").
type CLIRouteInput struct {
	Model      string `json:"model"`
	TargetSpec string `json:"target_spec"`
}

// CLIMITMTool describes one interceptable IDE/CLI tool in the TUI.
type CLIMITMTool struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Hosts       []string `json:"hosts"`
	DNSActive   bool     `json:"dns_active"`
}

// CLIMITMStatus reports MITM runtime, certificate, and per-tool DNS status.
type CLIMITMStatus struct {
	Configured  bool          `json:"configured"`
	Running     bool          `json:"running"`
	ListenAddr  string        `json:"listen_addr,omitempty"`
	CertExists  bool          `json:"cert_exists"`
	CertTrusted bool          `json:"cert_trusted"`
	CertPath    string        `json:"cert_path,omitempty"`
	IsAdmin     bool          `json:"is_admin"`
	Tools       []CLIMITMTool `json:"tools"`
}

// CLIMITMActionInput executes a MITM action ("start", "stop", "trust-cert",
// "dns-enable", "dns-disable").
type CLIMITMActionInput struct {
	Action string `json:"action"`
	Tool   string `json:"tool,omitempty"`
}

// CLILogEntry is a compact request log item for live TUI inspection.
type CLILogEntry struct {
	ID               string    `json:"id"`
	Timestamp        time.Time `json:"timestamp"`
	Method           string    `json:"method"`
	Endpoint         string    `json:"endpoint"`
	Protocol         string    `json:"protocol"`
	Source           string    `json:"source,omitempty"`
	Model            string    `json:"model,omitempty"`
	ProviderID       string    `json:"provider_id,omitempty"`
	ProviderProtocol string    `json:"provider_protocol,omitempty"`
	UpstreamModel    string    `json:"upstream_model,omitempty"`
	Stream           bool      `json:"stream"`
	Status           string    `json:"status"`
	StatusCode       int       `json:"status_code"`
	DurationMS       int64     `json:"duration_ms"`
	Bytes            int64     `json:"bytes"`
	Error            string    `json:"error,omitempty"`
}

// CLILogsResponse wraps a filtered slice of live request log entries.
type CLILogsResponse struct {
	Version uint64        `json:"version"`
	Entries []CLILogEntry `json:"entries"`
}
