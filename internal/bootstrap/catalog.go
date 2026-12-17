package bootstrap

import (
	"context"
	"fmt"

	"github.com/phongsathornpt/kokekokkor/internal/config"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/repository"
)

// resolveCatalog opens the SQLite-backed provider catalog. Providers,
// credentials, protocol defaults, and model routes are configured exclusively
// through the admin UI and persisted in this database.
func resolveCatalog(ctx context.Context, cfg config.Config) (domaincatalog.Snapshot, *repository.Store, error) {
	if cfg.DatabaseDSN == "" {
		return domaincatalog.Snapshot{}, nil, fmt.Errorf("sqlite database DSN is required for the provider catalog")
	}
	store, err := repository.Open(ctx, cfg.DatabaseDSN)
	if err != nil {
		return domaincatalog.Snapshot{}, nil, err
	}
	snapshot, err := store.Load(ctx)
	if err != nil {
		_ = store.Close()
		return domaincatalog.Snapshot{}, nil, err
	}
	return snapshot, store, nil
}

func routingInputs(snapshot domaincatalog.Snapshot, credentials map[string]string) ([]provider.Target, map[provider.Protocol]string, map[string][]provider.RouteTarget) {
	targets := make([]provider.Target, 0, len(snapshot.Providers))
	for _, item := range snapshot.Providers {
		if !item.Enabled {
			continue
		}
		targets = append(targets, provider.Target{
			ID: item.ID, Protocol: item.Protocol, BaseURL: item.BaseURL, APIKey: credentials[item.ID],
		})
	}
	defaults := make(map[provider.Protocol]string, len(snapshot.Defaults))
	for protocolName, providerID := range snapshot.Defaults {
		defaults[protocolName] = providerID
	}
	routes := make(map[string][]provider.RouteTarget, len(snapshot.Routes))
	for model, persistedTargets := range snapshot.Routes {
		routeTargets := make([]provider.RouteTarget, 0, len(persistedTargets))
		for _, target := range persistedTargets {
			routeTargets = append(routeTargets, provider.RouteTarget{ProviderID: target.ProviderID, Model: target.Model})
		}
		routes[model] = routeTargets
	}
	return targets, defaults, routes
}

func protocolDefaultTarget(targets []provider.Target, defaults map[provider.Protocol]string, protocolName provider.Protocol) *provider.Target {
	providerID := defaults[protocolName]
	for _, target := range targets {
		if target.ID == providerID && target.EffectiveProtocol() == protocolName {
			copy := target
			return &copy
		}
	}
	return nil
}
