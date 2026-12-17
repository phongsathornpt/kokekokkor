package handler

import (
	"context"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

func (h *manageableAdminHandler) buildOverviewData(ctx context.Context, snapshot domaincatalog.Snapshot, mitmStatus *domainmitm.Status) (model.OverviewData, error) {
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
	if mitmStatus != nil {
		data.MITMConfigured = true
		data.MITMRunning = mitmStatus.Running
		data.MITMCertExists = mitmStatus.CertExists
		data.MITMCertTrusted = mitmStatus.CertTrusted
	}
	return data, nil
}
