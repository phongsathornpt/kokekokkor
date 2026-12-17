package handler

import (
	"context"

	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

func (h *manageableAdminHandler) buildOverviewData(ctx context.Context) (model.OverviewData, error) {
	snapshot, err := h.loadSnapshot(ctx)
	if err != nil {
		return model.OverviewData{}, err
	}
	providers, err := h.buildProviderViews(ctx, snapshot)
	if err != nil {
		return model.OverviewData{}, err
	}
	defaults := buildDefaultViews(snapshot)
	routes := buildRouteViews(snapshot)
	data := model.OverviewData{
		ProviderTotal:  len(providers),
		KeyConfigured:  0,
		OAuthConnected: 0,
		DefaultTotal:   len(defaults),
		RouteTotal:     len(routes),
		Providers:      providers,
		Defaults:       defaults,
	}
	for _, item := range providers {
		if item.Enabled {
			data.ProviderEnabled++
		}
		if item.APIKey {
			data.KeyConfigured++
		}
		if item.OAuthConnected {
			data.OAuthConnected++
		}
	}
	for _, item := range defaults {
		if item.ProviderID != "" {
			data.DefaultSet++
		}
	}
	if h.mitm != nil {
		st := h.mitm.Status(ctx)
		data.MITMConfigured = true
		data.MITMRunning = st.Running
		data.MITMCertExists = st.CertExists
		data.MITMCertTrusted = st.CertTrusted
	}
	return data, nil
}
