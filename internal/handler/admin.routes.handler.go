package handler

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

func buildDefaultViews(snapshot domaincatalog.Snapshot) []model.DefaultView {
	defaults := make([]model.DefaultView, 0, 3)
	for _, protocolName := range []provider.Protocol{provider.ProtocolOpenAI, provider.ProtocolAnthropic, provider.ProtocolGemini} {
		defaults = append(defaults, model.DefaultView{Protocol: string(protocolName), ProviderID: snapshot.Defaults[protocolName]})
	}
	return defaults
}

func buildRouteViews(snapshot domaincatalog.Snapshot) []model.RouteView {
	routes := make([]model.RouteView, 0, len(snapshot.Routes))
	for modelName, targets := range snapshot.Routes {
		view := model.RouteView{Model: modelName, Targets: make([]string, 0, len(targets))}
		specs := make([]string, 0, len(targets))
		for _, target := range targets {
			label := target.ProviderID
			spec := target.ProviderID
			if target.Model != "" {
				label += " → " + target.Model
				spec += ":" + target.Model
			}
			view.Targets = append(view.Targets, label)
			specs = append(specs, spec)
		}
		view.TargetSpec = strings.Join(specs, ", ")
		routes = append(routes, view)
	}
	sort.Slice(routes, func(i, j int) bool { return routes[i].Model < routes[j].Model })
	return routes
}

func buildProviderOptions(snapshot domaincatalog.Snapshot) []model.ProviderOption {
	options := make([]model.ProviderOption, 0, len(snapshot.Providers))
	for _, item := range snapshot.Providers {
		options = append(options, model.ProviderOption{ID: item.ID, Protocol: string(item.Protocol)})
	}
	sort.Slice(options, func(i, j int) bool { return options[i].ID < options[j].ID })
	return options
}

func buildRouteOptions(routes []model.RouteView) []model.RouteOption {
	options := make([]model.RouteOption, 0, len(routes))
	for _, route := range routes {
		options = append(options, model.RouteOption{Model: route.Model, TargetSpec: route.TargetSpec})
	}
	return options
}

func (h *manageableAdminHandler) buildRoutesData(ctx context.Context) (model.RoutesData, error) {
	snapshot, err := h.loadSnapshot(ctx)
	if err != nil {
		return model.RoutesData{}, err
	}
	return model.RoutesData{
		CSRF:      AdminCSRFToken(ctx),
		Editable:  h.catalog != nil,
		Defaults:  buildDefaultViews(snapshot),
		Routes:    buildRouteViews(snapshot),
		Providers: buildProviderOptions(snapshot),
	}, nil
}

func (h *manageableAdminHandler) setDefault(w http.ResponseWriter, r *http.Request) {
	if h.catalog == nil {
		writeMutationError(w, http.StatusConflict, "catalog_read_only", "catalog editing requires SQLite persistence")
		return
	}
	protocolName := provider.Protocol(strings.TrimSpace(r.FormValue("protocol")))
	switch protocolName {
	case provider.ProtocolOpenAI, provider.ProtocolAnthropic, provider.ProtocolGemini:
	default:
		writeMutationError(w, http.StatusBadRequest, "invalid_protocol", "invalid protocol")
		return
	}
	if err := h.catalog.SetDefault(r.Context(), protocolName, r.FormValue("provider_id")); err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) setRoute(w http.ResponseWriter, r *http.Request) {
	if h.catalog == nil {
		writeMutationError(w, http.StatusConflict, "catalog_read_only", "catalog editing requires SQLite persistence")
		return
	}
	targets, err := parseRouteTargets(r.FormValue("targets"))
	if err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := h.catalog.SetRoute(r.Context(), r.FormValue("model"), targets); err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) deleteRoute(w http.ResponseWriter, r *http.Request) {
	if h.catalog == nil {
		writeMutationError(w, http.StatusConflict, "catalog_read_only", "catalog editing requires SQLite persistence")
		return
	}
	if err := h.catalog.DeleteRoute(r.Context(), r.FormValue("model")); err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	mutationOK(w)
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
		targets = append(targets, domaincatalog.RouteTarget{ProviderID: providerID, Model: strings.TrimSpace(model)})
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("route must contain at least one target")
	}
	return targets, nil
}
