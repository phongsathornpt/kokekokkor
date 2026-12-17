package provider

import (
	"context"
	"fmt"
	"sync/atomic"
)

type Router interface {
	Resolve(context.Context, Request) (Plan, error)
}

type snapshot struct {
	providers          map[string]Target
	modelRoutes        map[string][]RouteTarget
	defaultProviderIDs map[Protocol]string
}

// Table is a lock-free read router. Replace builds a complete immutable
// snapshot before publishing it atomically, so requests never observe partial
// configuration updates.
type Table struct {
	snapshot atomic.Pointer[snapshot]
}

func NewProtocolTable(targets []Target, defaultProviderIDs map[Protocol]string, modelRoutes map[string][]RouteTarget) (*Table, error) {
	router := &Table{}
	if err := router.ReplaceProtocols(targets, defaultProviderIDs, modelRoutes); err != nil {
		return nil, err
	}
	return router, nil
}

func (r *Table) ReplaceProtocols(targets []Target, defaultProviderIDs map[Protocol]string, modelRoutes map[string][]RouteTarget) error {
	next, err := buildSnapshot(targets, defaultProviderIDs, modelRoutes)
	if err != nil {
		return err
	}
	r.snapshot.Store(next)
	return nil
}

func (r *Table) Resolve(_ context.Context, request Request) (Plan, error) {
	current := r.snapshot.Load()
	if current == nil {
		return Plan{}, ErrNoRoute
	}

	if request.Model != "" {
		if route, ok := current.modelRoutes[request.Model]; ok {
			attempts := make([]Attempt, 0, len(route))
			firstUnknown := ""
			for _, routeTarget := range route {
				target, ok := current.providers[routeTarget.ProviderID]
				if !ok {
					if firstUnknown == "" {
						firstUnknown = routeTarget.ProviderID
					}
					continue
				}
				upstreamModel := routeTarget.Model
				if upstreamModel == "" {
					upstreamModel = request.Model
				}
				attempts = append(attempts, Attempt{Target: target, Model: upstreamModel})
			}
			if len(attempts) == 0 {
				if firstUnknown == "" {
					return Plan{}, ErrNoRoute
				}
				return Plan{}, fmt.Errorf("%w: %s", ErrUnknownProvider, firstUnknown)
			}
			return Plan{RequestedModel: request.Model, Attempts: attempts}, nil
		}
	}

	protocol := request.Protocol
	if protocol == "" {
		protocol = ProtocolOpenAI
	}
	defaultProviderID := current.defaultProviderIDs[protocol]
	if defaultProviderID == "" {
		return Plan{}, ErrNoRoute
	}
	target, ok := current.providers[defaultProviderID]
	if !ok {
		return Plan{}, fmt.Errorf("%w: %s", ErrUnknownProvider, defaultProviderID)
	}
	return Plan{
		RequestedModel: request.Model,
		Attempts: []Attempt{{
			Target: target,
			Model:  request.Model,
		}},
	}, nil
}

func (r *Table) Ready() bool {
	current := r.snapshot.Load()
	if current == nil || len(current.providers) == 0 {
		return false
	}
	return len(current.defaultProviderIDs) != 0 || len(current.modelRoutes) != 0
}

func buildSnapshot(targets []Target, defaultProviderIDs map[Protocol]string, modelRoutes map[string][]RouteTarget) (*snapshot, error) {
	providers := make(map[string]Target, len(targets))
	for _, target := range targets {
		if target.ID == "" {
			return nil, ErrInvalidProviderID
		}
		if _, exists := providers[target.ID]; exists {
			return nil, fmt.Errorf("%w: %s", ErrDuplicateProvider, target.ID)
		}
		target.Protocol = target.EffectiveProtocol()
		switch target.Protocol {
		case ProtocolOpenAI, ProtocolAnthropic, ProtocolGemini:
		default:
			return nil, fmt.Errorf("%w: %q", ErrInvalidProtocol, target.Protocol)
		}
		providers[target.ID] = target
	}

	defaults := make(map[Protocol]string, len(defaultProviderIDs))
	for protocol, providerID := range defaultProviderIDs {
		if providerID == "" {
			continue
		}
		switch protocol {
		case ProtocolOpenAI, ProtocolAnthropic, ProtocolGemini:
		default:
			return nil, fmt.Errorf("%w: %q", ErrInvalidProtocol, protocol)
		}
		target, ok := providers[providerID]
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrUnknownProvider, providerID)
		}
		if target.Protocol != protocol {
			return nil, fmt.Errorf("%w: default %s provider %q speaks %s", ErrInvalidProtocol, protocol, providerID, target.Protocol)
		}
		defaults[protocol] = providerID
	}

	routes := make(map[string][]RouteTarget, len(modelRoutes))
	for model, route := range modelRoutes {
		if model == "" {
			return nil, fmt.Errorf("%w: model name must not be empty", ErrInvalidRoute)
		}
		if len(route) == 0 {
			return nil, fmt.Errorf("%w: model %q has no targets", ErrInvalidRoute, model)
		}

		cloned := make([]RouteTarget, len(route))
		copy(cloned, route)
		for _, routeTarget := range cloned {
			if routeTarget.ProviderID == "" {
				return nil, fmt.Errorf("%w: model %q has an empty provider", ErrInvalidRoute, model)
			}
			if _, ok := providers[routeTarget.ProviderID]; !ok {
				return nil, fmt.Errorf("%w: %s", ErrUnknownProvider, routeTarget.ProviderID)
			}
		}
		routes[model] = cloned
	}

	return &snapshot{
		providers:          providers,
		modelRoutes:        routes,
		defaultProviderIDs: defaults,
	}, nil
}
