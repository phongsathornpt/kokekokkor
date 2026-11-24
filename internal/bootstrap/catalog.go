package bootstrap

import (
	"context"
	"fmt"
	"log/slog"
	"sort"

	"github.com/phongsathornpt/kokekokkor/internal/application/routing"
	"github.com/phongsathornpt/kokekokkor/internal/config"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	sqlitestore "github.com/phongsathornpt/kokekokkor/internal/persistence/sqlite"
)

// resolveCatalog implements scope A precedence: the environment snapshot seeds
// an empty database exactly once; a non-empty database is authoritative and
// the environment catalog is ignored. Divergences are logged explicitly so
// operators never observe a silent merge.
func resolveCatalog(ctx context.Context, cfg config.Config, logger *slog.Logger) (domaincatalog.Snapshot, *sqlitestore.Store, error) {
	configured := catalogFromConfig(cfg)
	if cfg.DatabaseDSN == "" {
		return configured, nil, nil
	}
	store, err := sqlitestore.Open(ctx, cfg.DatabaseDSN)
	if err != nil {
		return domaincatalog.Snapshot{}, nil, err
	}
	persisted, err := store.Load(ctx)
	if err != nil {
		_ = store.Close()
		return domaincatalog.Snapshot{}, nil, err
	}
	if catalogIsEmpty(persisted) {
		if err := store.Replace(ctx, configured); err != nil {
			_ = store.Close()
			return domaincatalog.Snapshot{}, nil, err
		}
		if logger != nil {
			logger.Info("catalog seeded from environment",
				"providers", len(configured.Providers),
				"defaults", len(configured.Defaults),
				"routes", len(configured.Routes))
		}
		return configured, store, nil
	}
	if diffs := catalogDivergence(configured, persisted); len(diffs) > 0 {
		if logger != nil {
			logger.Warn("persisted catalog diverges from environment; persisted catalog wins",
				"differences", diffs)
		}
	}
	return persisted, store, nil
}

// catalogDivergence reports human-readable differences between the environment
// snapshot and the persisted snapshot without merging either side. The result
// is deterministic: providers, protocols, and models are compared in sorted
// order. Snapshots carry no secrets, so including IDs and URLs is safe.
func catalogDivergence(configured, persisted domaincatalog.Snapshot) []string {
	var diffs []string
	configuredProviders := make(map[string]domaincatalog.Provider, len(configured.Providers))
	for _, item := range configured.Providers {
		configuredProviders[item.ID] = item
	}
	persistedProviders := make(map[string]domaincatalog.Provider, len(persisted.Providers))
	for _, item := range persisted.Providers {
		persistedProviders[item.ID] = item
	}
	ids := make([]string, 0, len(configuredProviders)+len(persistedProviders))
	seen := make(map[string]struct{}, len(configuredProviders)+len(persistedProviders))
	for id := range configuredProviders {
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for id := range persistedProviders {
		if _, ok := seen[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		configuredItem, inEnv := configuredProviders[id]
		persistedItem, inDB := persistedProviders[id]
		switch {
		case inEnv && !inDB:
			diffs = append(diffs, fmt.Sprintf("provider %q present in environment but missing in persisted catalog", id))
		case !inEnv && inDB:
			diffs = append(diffs, fmt.Sprintf("provider %q present in persisted catalog but missing in environment", id))
		default:
			if configuredItem.Protocol != persistedItem.Protocol {
				diffs = append(diffs, fmt.Sprintf("provider %q protocol differs: environment %q, persisted %q", id, configuredItem.Protocol, persistedItem.Protocol))
			}
			if configuredItem.BaseURL != persistedItem.BaseURL {
				diffs = append(diffs, fmt.Sprintf("provider %q base_url differs", id))
			}
			if configuredItem.Enabled != persistedItem.Enabled {
				diffs = append(diffs, fmt.Sprintf("provider %q enabled differs: environment %v, persisted %v", id, configuredItem.Enabled, persistedItem.Enabled))
			}
		}
	}
	protocols := make([]provider.Protocol, 0, len(configured.Defaults)+len(persisted.Defaults))
	seenProtocols := make(map[provider.Protocol]struct{}, len(configured.Defaults)+len(persisted.Defaults))
	for protocolName := range configured.Defaults {
		seenProtocols[protocolName] = struct{}{}
		protocols = append(protocols, protocolName)
	}
	for protocolName := range persisted.Defaults {
		if _, ok := seenProtocols[protocolName]; !ok {
			protocols = append(protocols, protocolName)
		}
	}
	sort.Slice(protocols, func(i, j int) bool { return protocols[i] < protocols[j] })
	for _, protocolName := range protocols {
		configuredDefault := configured.Defaults[protocolName]
		persistedDefault := persisted.Defaults[protocolName]
		if configuredDefault != persistedDefault {
			diffs = append(diffs, fmt.Sprintf("default %q differs: environment %q, persisted %q", protocolName, configuredDefault, persistedDefault))
		}
	}
	models := make([]string, 0, len(configured.Routes)+len(persisted.Routes))
	seenModels := make(map[string]struct{}, len(configured.Routes)+len(persisted.Routes))
	for model := range configured.Routes {
		seenModels[model] = struct{}{}
		models = append(models, model)
	}
	for model := range persisted.Routes {
		if _, ok := seenModels[model]; !ok {
			models = append(models, model)
		}
	}
	sort.Strings(models)
	for _, model := range models {
		configuredTargets := configured.Routes[model]
		persistedTargets := persisted.Routes[model]
		if !equalRouteTargets(configuredTargets, persistedTargets) {
			diffs = append(diffs, fmt.Sprintf("route %q differs: environment has %d target(s), persisted catalog has %d target(s)", model, len(configuredTargets), len(persistedTargets)))
		}
	}
	return diffs
}

func equalRouteTargets(a, b []domaincatalog.RouteTarget) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func catalogFromConfig(cfg config.Config) domaincatalog.Snapshot {
	snapshot := domaincatalog.Snapshot{
		Providers: make([]domaincatalog.Provider, 0, len(cfg.Providers)+2),
		Defaults:  make(map[provider.Protocol]string, 3),
		Routes:    make(map[string][]domaincatalog.RouteTarget, len(cfg.ModelRoutes)),
	}
	for _, item := range cfg.Providers {
		snapshot.Providers = append(snapshot.Providers, domaincatalog.Provider{
			ID: item.ID, Protocol: provider.ProtocolOpenAI, BaseURL: item.BaseURL, Enabled: true,
		})
	}
	if cfg.DefaultProviderID != "" {
		snapshot.Defaults[provider.ProtocolOpenAI] = cfg.DefaultProviderID
	}
	if cfg.Anthropic.BaseURL != "" {
		snapshot.Providers = append(snapshot.Providers, domaincatalog.Provider{
			ID: cfg.Anthropic.ID, Protocol: provider.ProtocolAnthropic, BaseURL: cfg.Anthropic.BaseURL, Enabled: true,
		})
		snapshot.Defaults[provider.ProtocolAnthropic] = cfg.Anthropic.ID
	}
	if cfg.Gemini.BaseURL != "" {
		snapshot.Providers = append(snapshot.Providers, domaincatalog.Provider{
			ID: cfg.Gemini.ID, Protocol: provider.ProtocolGemini, BaseURL: cfg.Gemini.BaseURL, Enabled: true,
		})
		snapshot.Defaults[provider.ProtocolGemini] = cfg.Gemini.ID
	}
	for model, configuredTargets := range cfg.ModelRoutes {
		targets := make([]domaincatalog.RouteTarget, 0, len(configuredTargets))
		for _, target := range configuredTargets {
			targets = append(targets, domaincatalog.RouteTarget{ProviderID: target.ProviderID, Model: target.Model})
		}
		snapshot.Routes[model] = targets
	}
	return snapshot
}

func catalogIsEmpty(snapshot domaincatalog.Snapshot) bool {
	return len(snapshot.Providers) == 0 && len(snapshot.Defaults) == 0 && len(snapshot.Routes) == 0
}

func routingInputs(snapshot domaincatalog.Snapshot, credentials map[string]string) ([]provider.Target, map[provider.Protocol]string, map[string][]routing.RouteTarget) {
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
	routes := make(map[string][]routing.RouteTarget, len(snapshot.Routes))
	for model, persistedTargets := range snapshot.Routes {
		routeTargets := make([]routing.RouteTarget, 0, len(persistedTargets))
		for _, target := range persistedTargets {
			routeTargets = append(routeTargets, routing.RouteTarget{ProviderID: target.ProviderID, Model: target.Model})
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
