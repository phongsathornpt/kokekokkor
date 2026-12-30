package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/domain/requestlog"
	"github.com/phongsathornpt/kokekokkor/internal/version"
)

const (
	// CLITokenHeader carries the HMAC-derived token for loopback `tui --attach`.
	CLITokenHeader = "X-Kokekokkor-CLI-Token"
	// CLIAPIPrefix prefixes all loopback CLI JSON control endpoints.
	CLIAPIPrefix = "/admin/api/cli/"
)

// CLITokenVerifier validates the loopback CLI token header.
type CLITokenVerifier interface {
	Verify(token string) bool
}

// CLIAdminConfig wires dependencies for the loopback CLI control API.
type CLIAdminConfig struct {
	Verifier    CLITokenVerifier
	Snapshot    domaincatalog.Snapshot
	Catalog     CatalogEditor
	Credentials CredentialEditor
	Tokens      TokenStore
	OAuthIDs    []string
	MITM        MITMAdmin
	Logs        RequestLogReader
	Ready       func() bool
	ListenAddr  string
	StartedAt   time.Time
}

type cliAdminHandler struct {
	cfg      CLIAdminConfig
	oauthIDs map[string]struct{}
}

// NewCLIAdminHandler serves loopback-only JSON endpoints authenticated via
// X-Kokekokkor-CLI-Token for `kokekokkor tui --attach`.
func NewCLIAdminHandler(cfg CLIAdminConfig) http.Handler {
	oauthIDs := make(map[string]struct{}, len(cfg.OAuthIDs))
	for _, id := range cfg.OAuthIDs {
		oauthIDs[id] = struct{}{}
	}
	if cfg.StartedAt.IsZero() {
		cfg.StartedAt = time.Now().UTC()
	}
	return &cliAdminHandler{cfg: cfg, oauthIDs: oauthIDs}
}

func (h *cliAdminHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setAdminSecurityHeaders(w.Header())
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")

	// Strict loopback check: inspect only r.RemoteAddr and ignore X-Forwarded-For
	// or other proxy headers so remote callers can never spoof loopback.
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		writeCLIError(w, http.StatusUnauthorized, "loopback_required", "CLI API accepts loopback connections only")
		return
	}
	if h.cfg.Verifier == nil || !h.cfg.Verifier.Verify(strings.TrimSpace(r.Header.Get(CLITokenHeader))) {
		writeCLIError(w, http.StatusUnauthorized, "invalid_cli_token", "invalid CLI token")
		return
	}

	switch r.URL.Path {
	case CLIAPIPrefix + "overview":
		h.handleOverview(w, r)
	case CLIAPIPrefix + "logs":
		h.handleLogs(w, r)
	case CLIAPIPrefix + "providers":
		h.handleListProviders(w, r)
	case CLIAPIPrefix + "providers/toggle":
		h.handleToggleProvider(w, r)
	case CLIAPIPrefix + "providers/api-key":
		h.handleSetAPIKey(w, r)
	case CLIAPIPrefix + "routes":
		if r.Method == http.MethodPost {
			h.handleSetRoute(w, r)
		} else {
			h.handleListRoutes(w, r)
		}
	case CLIAPIPrefix + "routes/delete":
		h.handleDeleteRoute(w, r)
	case CLIAPIPrefix + "defaults":
		h.handleSetDefault(w, r)
	case CLIAPIPrefix + "mitm":
		h.handleMITMStatus(w, r)
	case CLIAPIPrefix + "mitm/action":
		h.handleMITMAction(w, r)
	default:
		writeCLIError(w, http.StatusNotFound, "not_found", "unknown CLI endpoint")
	}
}

func isLoopbackRemoteAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		host = strings.TrimSpace(remoteAddr)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.Unmap().IsLoopback()
}

func (h *cliAdminHandler) loadSnapshot(ctx context.Context) (domaincatalog.Snapshot, error) {
	if h.cfg.Catalog != nil {
		return h.cfg.Catalog.Load(ctx)
	}
	return h.cfg.Snapshot, nil
}

func (h *cliAdminHandler) handleOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, "GET")
		return
	}
	snapshot, err := h.loadSnapshot(r.Context())
	if err != nil {
		writeCLIError(w, http.StatusInternalServerError, "snapshot_failed", err.Error())
		return
	}
	info := version.Get()
	out := dto.CLIOverview{
		Version:       info.Version,
		Commit:        info.Commit,
		ListenAddr:    h.cfg.ListenAddr,
		Ready:         h.cfg.Ready == nil || h.cfg.Ready(),
		UptimeSeconds: int64(time.Since(h.cfg.StartedAt).Seconds()),
		ProviderCount: len(snapshot.Providers),
		RouteCount:    len(snapshot.Routes),
	}
	if h.cfg.Logs != nil {
		snap := h.cfg.Logs.Snapshot(requestlog.Filter{Limit: 1})
		out.TotalRequests = snap.Stats.Total
		out.SuccessCount = snap.Stats.Success
		out.ErrorCount = snap.Stats.Error
		out.PendingCount = snap.Stats.Pending
		out.AvgDurationMS = snap.Stats.AvgDuration.Milliseconds()
		out.TotalBytes = snap.Stats.TotalBytes
	}
	if h.cfg.MITM != nil {
		st := h.cfg.MITM.Status(r.Context())
		out.MITMConfigured = true
		out.MITMRunning = st.Running
		out.MITMCertTrust = st.CertTrusted
	}
	writeCLIJSON(w, http.StatusOK, out)
}

func (h *cliAdminHandler) handleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, "GET")
		return
	}
	q := r.URL.Query()
	limit := 100
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 && parsed <= 500 {
			limit = parsed
		}
	}
	filter := requestlog.Filter{
		Status:   q.Get("status"),
		Protocol: q.Get("protocol"),
		Provider: q.Get("provider"),
		Query:    q.Get("query"),
		Limit:    limit,
	}
	out := dto.CLILogsResponse{Entries: []dto.CLILogEntry{}}
	if h.cfg.Logs != nil {
		snap := h.cfg.Logs.Snapshot(filter)
		out.Version = snap.Version
		out.Entries = make([]dto.CLILogEntry, 0, len(snap.Entries))
		for _, entry := range snap.Entries {
			out.Entries = append(out.Entries, dto.CLILogEntry{
				ID:               entry.ID,
				Timestamp:        entry.Timestamp,
				Method:           entry.Method,
				Endpoint:         entry.Endpoint,
				Protocol:         entry.Protocol,
				Source:           entry.Source,
				Model:            entry.Model,
				ProviderID:       entry.ProviderID,
				ProviderProtocol: entry.ProviderProtocol,
				UpstreamModel:    entry.UpstreamModel,
				Stream:           entry.Stream,
				Status:           entry.Status,
				StatusCode:       entry.StatusCode,
				DurationMS:       entry.Duration.Milliseconds(),
				Bytes:            entry.Bytes,
				Error:            entry.Error,
			})
		}
	}
	writeCLIJSON(w, http.StatusOK, out)
}

func (h *cliAdminHandler) handleListProviders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, "GET")
		return
	}
	snapshot, err := h.loadSnapshot(r.Context())
	if err != nil {
		writeCLIError(w, http.StatusInternalServerError, "snapshot_failed", err.Error())
		return
	}
	catEditable := h.cfg.Catalog != nil
	credEditable := h.cfg.Credentials != nil && h.cfg.Credentials.Editable()
	out := make([]dto.CLIProvider, 0, len(snapshot.Providers))
	for _, item := range snapshot.Providers {
		_, oauthAvail := h.oauthIDs[item.ID]
		connected := false
		email := ""
		if oauthAvail && h.cfg.Tokens != nil {
			tok, tokErr := h.cfg.Tokens.Get(r.Context(), item.ID)
			if tokErr == nil {
				connected = true
				email = tok.Email
			} else if !errors.Is(tokErr, ErrTokenNotFound) {
				writeCLIError(w, http.StatusInternalServerError, "token_load_failed", tokErr.Error())
				return
			}
		}
		hasKey := h.cfg.Credentials != nil && h.cfg.Credentials.HasAPIKey(item.ID)
		out = append(out, dto.CLIProvider{
			ID:                 item.ID,
			Protocol:           string(item.Protocol),
			BaseURL:            item.BaseURL,
			Enabled:            item.Enabled,
			HasAPIKey:          hasKey,
			OAuthAvailable:     oauthAvail,
			OAuthConnected:     connected,
			OAuthEmail:         email,
			Editable:           catEditable,
			CredentialEditable: credEditable,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	writeCLIJSON(w, http.StatusOK, out)
}

func (h *cliAdminHandler) handleToggleProvider(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, "POST")
		return
	}
	if h.cfg.Catalog == nil {
		writeCLIError(w, http.StatusConflict, "catalog_read_only", "catalog editing requires SQLite persistence")
		return
	}
	var in dto.CLIProviderToggleInput
	if !decodeCLIJSON(w, r, &in) {
		return
	}
	if err := h.cfg.Catalog.SetProviderEnabled(r.Context(), strings.TrimSpace(in.ProviderID), in.Enabled); err != nil {
		writeCLIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	writeCLIJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *cliAdminHandler) handleSetAPIKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, "POST")
		return
	}
	if h.cfg.Credentials == nil || !h.cfg.Credentials.Editable() {
		writeCLIError(w, http.StatusConflict, "credentials_read_only", "credential editing requires encrypted SQLite storage")
		return
	}
	var in dto.CLIAPIKeyInput
	if !decodeCLIJSON(w, r, &in) {
		return
	}
	pid := strings.TrimSpace(in.ProviderID)
	if pid == "" {
		writeCLIError(w, http.StatusBadRequest, "invalid_request", "provider_id is required")
		return
	}
	if strings.TrimSpace(in.APIKey) == "" {
		if err := h.cfg.Credentials.DeleteAPIKey(r.Context(), pid); err != nil {
			writeCLIError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
	} else {
		if err := h.cfg.Credentials.SetAPIKey(r.Context(), pid, in.APIKey); err != nil {
			writeCLIError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
	}
	writeCLIJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *cliAdminHandler) handleListRoutes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, "GET")
		return
	}
	snapshot, err := h.loadSnapshot(r.Context())
	if err != nil {
		writeCLIError(w, http.StatusInternalServerError, "snapshot_failed", err.Error())
		return
	}
	editable := h.cfg.Catalog != nil
	defaults := make([]dto.CLIDefaultRoute, 0, 3)
	for _, proto := range []provider.Protocol{provider.ProtocolOpenAI, provider.ProtocolAnthropic, provider.ProtocolGemini} {
		defaults = append(defaults, dto.CLIDefaultRoute{Protocol: string(proto), ProviderID: snapshot.Defaults[proto]})
	}
	routes := make([]dto.CLIRoute, 0, len(snapshot.Routes))
	for modelName, targets := range snapshot.Routes {
		specs := make([]string, 0, len(targets))
		for _, target := range targets {
			spec := target.ProviderID
			if target.Model != "" {
				spec += ":" + target.Model
			}
			specs = append(specs, spec)
		}
		routes = append(routes, dto.CLIRoute{
			Model:      modelName,
			TargetSpec: strings.Join(specs, ", "),
			Editable:   editable,
		})
	}
	sort.Slice(routes, func(i, j int) bool { return routes[i].Model < routes[j].Model })
	writeCLIJSON(w, http.StatusOK, dto.CLIRoutesResponse{
		Editable: editable,
		Defaults: defaults,
		Routes:   routes,
	})
}

func (h *cliAdminHandler) handleSetRoute(w http.ResponseWriter, r *http.Request) {
	if h.cfg.Catalog == nil {
		writeCLIError(w, http.StatusConflict, "catalog_read_only", "catalog editing requires SQLite persistence")
		return
	}
	var in dto.CLIRouteInput
	if !decodeCLIJSON(w, r, &in) {
		return
	}
	targets, err := parseRouteTargets(in.TargetSpec)
	if err != nil {
		writeCLIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := h.cfg.Catalog.SetRoute(r.Context(), strings.TrimSpace(in.Model), targets); err != nil {
		writeCLIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	writeCLIJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *cliAdminHandler) handleDeleteRoute(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, "POST")
		return
	}
	if h.cfg.Catalog == nil {
		writeCLIError(w, http.StatusConflict, "catalog_read_only", "catalog editing requires SQLite persistence")
		return
	}
	var in dto.CLIRouteInput
	if !decodeCLIJSON(w, r, &in) {
		return
	}
	if err := h.cfg.Catalog.DeleteRoute(r.Context(), strings.TrimSpace(in.Model)); err != nil {
		writeCLIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	writeCLIJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *cliAdminHandler) handleSetDefault(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, "POST")
		return
	}
	if h.cfg.Catalog == nil {
		writeCLIError(w, http.StatusConflict, "catalog_read_only", "catalog editing requires SQLite persistence")
		return
	}
	var in dto.CLIDefaultRoute
	if !decodeCLIJSON(w, r, &in) {
		return
	}
	proto := provider.Protocol(strings.TrimSpace(in.Protocol))
	switch proto {
	case provider.ProtocolOpenAI, provider.ProtocolAnthropic, provider.ProtocolGemini:
	default:
		writeCLIError(w, http.StatusBadRequest, "invalid_protocol", "invalid protocol")
		return
	}
	if err := h.cfg.Catalog.SetDefault(r.Context(), proto, strings.TrimSpace(in.ProviderID)); err != nil {
		writeCLIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	writeCLIJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *cliAdminHandler) handleMITMStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, "GET")
		return
	}
	if h.cfg.MITM == nil {
		writeCLIJSON(w, http.StatusOK, dto.CLIMITMStatus{Configured: false, Tools: []dto.CLIMITMTool{}})
		return
	}
	st := h.cfg.MITM.Status(r.Context())
	tools := h.cfg.MITM.Tools()
	out := dto.CLIMITMStatus{
		Configured:  true,
		Running:     st.Running,
		ListenAddr:  st.ListenAddr,
		CertExists:  st.CertExists,
		CertTrusted: st.CertTrusted,
		CertPath:    st.CertPath,
		IsAdmin:     st.IsAdmin,
		Tools:       make([]dto.CLIMITMTool, 0, len(tools)),
	}
	for _, info := range tools {
		out.Tools = append(out.Tools, dto.CLIMITMTool{
			ID:          string(info.ID),
			Name:        info.Name,
			Description: info.Description,
			Hosts:       info.Hosts,
			DNSActive:   st.DNSStatus[info.ID],
		})
	}
	writeCLIJSON(w, http.StatusOK, out)
}

func (h *cliAdminHandler) handleMITMAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, "POST")
		return
	}
	if h.cfg.MITM == nil {
		writeCLIError(w, http.StatusConflict, "mitm_unavailable", "MITM subsystem is not configured")
		return
	}
	var in dto.CLIMITMActionInput
	if !decodeCLIJSON(w, r, &in) {
		return
	}
	var err error
	switch strings.TrimSpace(in.Action) {
	case "start":
		err = h.cfg.MITM.Start(r.Context())
	case "stop":
		err = h.cfg.MITM.Stop(r.Context())
	case "trust-cert":
		err = h.cfg.MITM.TrustCert(r.Context())
	case "dns-enable":
		err = h.cfg.MITM.EnableToolDNS(r.Context(), domainmitm.Tool(strings.TrimSpace(in.Tool)))
	case "dns-disable":
		err = h.cfg.MITM.DisableToolDNS(r.Context(), domainmitm.Tool(strings.TrimSpace(in.Tool)))
	default:
		writeCLIError(w, http.StatusBadRequest, "invalid_action", "unknown MITM action")
		return
	}
	if err != nil {
		writeCLIError(w, http.StatusBadRequest, "mitm_action_failed", err.Error())
		return
	}
	writeCLIJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func decodeCLIJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAdminFormBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		writeCLIError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return false
	}
	return true
}

func writeCLIJSON(w http.ResponseWriter, status int, payload any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeCLIError(w http.ResponseWriter, status int, code, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": message,
		},
	})
}
