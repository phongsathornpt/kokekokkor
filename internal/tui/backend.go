package tui

import (
	"context"
	"fmt"
	"strings"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
)

// Backend abstracts gateway data and mutations for both in-process (`local`)
// and HTTP loopback (`--attach`) TUI sessions.
type Backend interface {
	Mode() string
	BaseURL() string
	AdminURL() string
	CanHideToTray() bool

	Overview(ctx context.Context) (dto.CLIOverview, error)
	Logs(ctx context.Context, statusFilter, query string, limit int) (dto.CLILogsResponse, error)
	Providers(ctx context.Context) ([]dto.CLIProvider, error)
	ToggleProvider(ctx context.Context, providerID string, enabled bool) error
	SetAPIKey(ctx context.Context, providerID, apiKey string) error
	Routes(ctx context.Context) (dto.CLIRoutesResponse, error)
	SetRoute(ctx context.Context, model, targetSpec string) error
	DeleteRoute(ctx context.Context, model string) error
	MITMStatus(ctx context.Context) (dto.CLIMITMStatus, error)
	MITMAction(ctx context.Context, action, tool string) error
}

func parseRouteTargets(raw string) ([]domaincatalog.RouteTarget, error) {
	parts := strings.Split(raw, ",")
	targets := make([]domaincatalog.RouteTarget, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		providerID, model, _ := strings.Cut(part, ":")
		providerID = strings.TrimSpace(providerID)
		if providerID == "" {
			return nil, fmt.Errorf("route target provider must not be empty")
		}
		targets = append(targets, domaincatalog.RouteTarget{
			ProviderID: providerID,
			Model:      strings.TrimSpace(model),
		})
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("route must contain at least one target")
	}
	return targets, nil
}
