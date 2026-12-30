package tui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/bootstrap"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/domain/requestlog"
	"github.com/phongsathornpt/kokekokkor/internal/version"
)

type localBackend struct {
	svc      bootstrap.LocalServices
	oauthIDs map[string]struct{}
	baseURL  string
	adminURL string
}

// NewLocalBackend builds an in-process Backend backed directly by bootstrap.App services.
func NewLocalBackend(svc bootstrap.LocalServices) Backend {
	oauthIDs := make(map[string]struct{}, len(svc.OAuthIDs))
	for _, id := range svc.OAuthIDs {
		oauthIDs[id] = struct{}{}
	}
	baseURL := displayBaseURL(svc.ListenAddr)
	adminURL := ""
	if svc.AdminEnabled {
		adminURL = baseURL + "/admin"
	}
	return &localBackend{
		svc:      svc,
		oauthIDs: oauthIDs,
		baseURL:  baseURL,
		adminURL: adminURL,
	}
}

func displayBaseURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + strings.TrimSpace(addr)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func (b *localBackend) Mode() string        { return "local" }
func (b *localBackend) BaseURL() string     { return b.baseURL }
func (b *localBackend) AdminURL() string    { return b.adminURL }
func (b *localBackend) CanHideToTray() bool { return true }

func (b *localBackend) snapshot(ctx context.Context) (domaincatalog.Snapshot, error) {
	if b.svc.Catalog != nil {
		return b.svc.Catalog.Load(ctx)
	}
	return b.svc.Snapshot, nil
}

func (b *localBackend) Overview(ctx context.Context) (dto.CLIOverview, error) {
	snap, err := b.snapshot(ctx)
	if err != nil {
		return dto.CLIOverview{}, err
	}
	info := version.Get()
	started := b.svc.StartedAt
	if started.IsZero() {
		started = time.Now().UTC()
	}
	out := dto.CLIOverview{
		Version:       info.Version,
		Commit:        info.Commit,
		ListenAddr:    b.svc.ListenAddr,
		Ready:         b.svc.Ready == nil || b.svc.Ready(),
		UptimeSeconds: int64(time.Since(started).Seconds()),
		ProviderCount: len(snap.Providers),
		RouteCount:    len(snap.Routes),
	}
	if b.svc.Logs != nil {
		logSnap := b.svc.Logs.Snapshot(requestlog.Filter{Limit: 1})
		out.TotalRequests = logSnap.Stats.Total
		out.SuccessCount = logSnap.Stats.Success
		out.ErrorCount = logSnap.Stats.Error
		out.PendingCount = logSnap.Stats.Pending
		out.AvgDurationMS = logSnap.Stats.AvgDuration.Milliseconds()
		out.TotalBytes = logSnap.Stats.TotalBytes
	}
	if b.svc.MITM != nil {
		st := b.svc.MITM.Status(ctx)
		out.MITMConfigured = true
		out.MITMRunning = st.Running
		out.MITMCertTrust = st.CertTrusted
	}
	return out, nil
}

func (b *localBackend) Logs(_ context.Context, statusFilter, query string, limit int) (dto.CLILogsResponse, error) {
	out := dto.CLILogsResponse{Entries: []dto.CLILogEntry{}}
	if b.svc.Logs == nil {
		return out, nil
	}
	if limit <= 0 {
		limit = 100
	}
	snap := b.svc.Logs.Snapshot(requestlog.Filter{
		Status: statusFilter,
		Query:  query,
		Limit:  limit,
	})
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
	return out, nil
}

func (b *localBackend) Providers(ctx context.Context) ([]dto.CLIProvider, error) {
	snap, err := b.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	editable := b.svc.Catalog != nil
	credEditable := b.svc.Credentials != nil && b.svc.Credentials.Editable()
	out := make([]dto.CLIProvider, 0, len(snap.Providers))
	for _, item := range snap.Providers {
		_, oauthAvail := b.oauthIDs[item.ID]
		connected := false
		email := ""
		if oauthAvail && b.svc.Tokens != nil {
			tok, tokErr := b.svc.Tokens.Get(ctx, item.ID)
			if tokErr == nil {
				connected = true
				email = tok.Email
			} else if !errors.Is(tokErr, domainoauth.ErrTokenNotFound) {
				return nil, tokErr
			}
		}
		hasKey := b.svc.Credentials != nil && b.svc.Credentials.HasAPIKey(item.ID)
		out = append(out, dto.CLIProvider{
			ID:                 item.ID,
			Protocol:           string(item.Protocol),
			BaseURL:            item.BaseURL,
			Enabled:            item.Enabled,
			HasAPIKey:          hasKey,
			OAuthAvailable:     oauthAvail,
			OAuthConnected:     connected,
			OAuthEmail:         email,
			Editable:           editable,
			CredentialEditable: credEditable,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (b *localBackend) ToggleProvider(ctx context.Context, providerID string, enabled bool) error {
	if b.svc.Catalog == nil {
		return fmt.Errorf("catalog editing requires SQLite persistence")
	}
	return b.svc.Catalog.SetProviderEnabled(ctx, providerID, enabled)
}

func (b *localBackend) SetAPIKey(ctx context.Context, providerID, apiKey string) error {
	if b.svc.Credentials == nil || !b.svc.Credentials.Editable() {
		return fmt.Errorf("credential editing requires encrypted SQLite storage")
	}
	if strings.TrimSpace(apiKey) == "" {
		return b.svc.Credentials.DeleteAPIKey(ctx, providerID)
	}
	return b.svc.Credentials.SetAPIKey(ctx, providerID, apiKey)
}

func (b *localBackend) Routes(ctx context.Context) (dto.CLIRoutesResponse, error) {
	snap, err := b.snapshot(ctx)
	if err != nil {
		return dto.CLIRoutesResponse{}, err
	}
	editable := b.svc.Catalog != nil
	defaults := make([]dto.CLIDefaultRoute, 0, 3)
	for _, proto := range []provider.Protocol{provider.ProtocolOpenAI, provider.ProtocolAnthropic, provider.ProtocolGemini} {
		defaults = append(defaults, dto.CLIDefaultRoute{Protocol: string(proto), ProviderID: snap.Defaults[proto]})
	}
	routes := make([]dto.CLIRoute, 0, len(snap.Routes))
	for modelName, targets := range snap.Routes {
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
	return dto.CLIRoutesResponse{
		Editable: editable,
		Defaults: defaults,
		Routes:   routes,
	}, nil
}

func (b *localBackend) SetRoute(ctx context.Context, model, targetSpec string) error {
	if b.svc.Catalog == nil {
		return fmt.Errorf("catalog editing requires SQLite persistence")
	}
	targets, err := parseRouteTargets(targetSpec)
	if err != nil {
		return err
	}
	return b.svc.Catalog.SetRoute(ctx, strings.TrimSpace(model), targets)
}

func (b *localBackend) DeleteRoute(ctx context.Context, model string) error {
	if b.svc.Catalog == nil {
		return fmt.Errorf("catalog editing requires SQLite persistence")
	}
	return b.svc.Catalog.DeleteRoute(ctx, strings.TrimSpace(model))
}

func (b *localBackend) MITMStatus(ctx context.Context) (dto.CLIMITMStatus, error) {
	if b.svc.MITM == nil {
		return dto.CLIMITMStatus{Configured: false, Tools: []dto.CLIMITMTool{}}, nil
	}
	st := b.svc.MITM.Status(ctx)
	tools := b.svc.MITM.Tools()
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
	return out, nil
}

func (b *localBackend) MITMAction(ctx context.Context, action, tool string) error {
	if b.svc.MITM == nil {
		return fmt.Errorf("MITM subsystem is not configured")
	}
	switch action {
	case "start":
		return b.svc.MITM.Start(ctx)
	case "stop":
		return b.svc.MITM.Stop(ctx)
	case "trust-cert":
		return b.svc.MITM.TrustCert(ctx)
	case "dns-enable":
		return b.svc.MITM.EnableToolDNS(ctx, domainmitm.Tool(tool))
	case "dns-disable":
		return b.svc.MITM.DisableToolDNS(ctx, domainmitm.Tool(tool))
	default:
		return fmt.Errorf("unknown MITM action %q", action)
	}
}
