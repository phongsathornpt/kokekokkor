package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

func (h *manageableAdminHandler) buildProviderViews(ctx context.Context, snapshot domaincatalog.Snapshot) ([]model.ProviderView, error) {
	providers := make([]model.ProviderView, 0, len(snapshot.Providers))
	for _, item := range snapshot.Providers {
		_, oauthAvailable := h.oauthProviders[item.ID]
		connected := false
		oauthEmail := ""
		if oauthAvailable && h.tokens != nil {
			tokens, err := h.tokens.Get(ctx, item.ID)
			switch {
			case err == nil:
				connected = true
				oauthEmail = tokens.Email
			case errors.Is(err, ErrTokenNotFound):
			default:
				return nil, err
			}
		}
		apiKey := false
		if h.credentials != nil {
			apiKey = h.credentials.HasAPIKey(item.ID)
		}
		providers = append(providers, model.ProviderView{
			ID:             item.ID,
			Protocol:       string(item.Protocol),
			BaseURL:        item.BaseURL,
			Enabled:        item.Enabled,
			OAuthAvailable: oauthAvailable,
			OAuthConnected: connected,
			OAuthDevice:    oauthAvailable && h.deviceOAuth != nil && h.deviceOAuth.Supports(item.ID),
			OAuthEmail:     oauthEmail,
			APIKey:         apiKey,
		})
	}
	sort.Slice(providers, func(i, j int) bool { return providers[i].ID < providers[j].ID })
	return providers, nil
}

func (h *manageableAdminHandler) buildProvidersData(ctx context.Context, snapshot domaincatalog.Snapshot) (model.ProvidersData, error) {
	providers, err := h.buildProviderViews(ctx, snapshot)
	if err != nil {
		return model.ProvidersData{}, err
	}
	return model.ProvidersData{
		CSRF:               AdminCSRFToken(ctx),
		Editable:           h.catalog != nil,
		CredentialEditable: h.credentials != nil && h.credentials.Editable(),
		Providers:          providers,
	}, nil
}

func (h *manageableAdminHandler) disconnect(w http.ResponseWriter, r *http.Request) {
	providerID := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/admin/oauth/"))
	if providerID == "" || strings.Contains(providerID, "/") {
		http.NotFound(w, r)
		return
	}
	if _, ok := h.oauthProviders[providerID]; !ok || h.tokens == nil {
		http.NotFound(w, r)
		return
	}
	if err := h.tokens.Delete(r.Context(), providerID); err != nil && !errors.Is(err, ErrTokenNotFound) {
		writeMutationError(w, http.StatusInternalServerError, "oauth_disconnect_failed", "disconnect failed")
		return
	}
	if h.deviceOAuth != nil {
		_ = h.deviceOAuth.CancelProvider(r.Context(), providerID)
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) createProvider(w http.ResponseWriter, r *http.Request) {
	if h.catalog == nil {
		writeMutationError(w, http.StatusConflict, "catalog_read_only", "catalog editing requires SQLite persistence")
		return
	}
	item, err := providerFromForm(r, r.FormValue("provider_id"))
	if err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := h.catalog.CreateProvider(r.Context(), item); err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	created(w, r, "/admin#providers")
}

func (h *manageableAdminHandler) updateProvider(w http.ResponseWriter, r *http.Request) {
	if h.catalog == nil {
		writeMutationError(w, http.StatusConflict, "catalog_read_only", "catalog editing requires SQLite persistence")
		return
	}
	providerID := strings.TrimSpace(r.FormValue("provider_id"))
	item, err := providerFromForm(r, providerID)
	if err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := h.catalog.UpdateProvider(r.Context(), providerID, item); err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) deleteProvider(w http.ResponseWriter, r *http.Request) {
	if h.catalog == nil {
		writeMutationError(w, http.StatusConflict, "catalog_read_only", "catalog editing requires SQLite persistence")
		return
	}
	providerID := strings.TrimSpace(r.FormValue("provider_id"))
	if err := h.catalog.DeleteProvider(r.Context(), providerID); err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if h.credentials != nil {
		h.credentials.ForgetProvider(providerID)
	}
	mutationOK(w)
}

func providerFromForm(r *http.Request, providerID string) (domaincatalog.Provider, error) {
	protocolName := provider.Protocol(strings.TrimSpace(r.FormValue("protocol")))
	switch protocolName {
	case provider.ProtocolOpenAI, provider.ProtocolAnthropic, provider.ProtocolGemini:
	default:
		return domaincatalog.Provider{}, fmt.Errorf("invalid protocol")
	}
	enabled, err := strconv.ParseBool(strings.TrimSpace(r.FormValue("enabled")))
	if err != nil {
		return domaincatalog.Provider{}, fmt.Errorf("invalid enabled value")
	}
	return domaincatalog.Provider{
		ID:       strings.TrimSpace(providerID),
		Protocol: protocolName,
		BaseURL:  strings.TrimSpace(r.FormValue("base_url")),
		Enabled:  enabled,
	}, nil
}

func (h *manageableAdminHandler) toggleProvider(w http.ResponseWriter, r *http.Request) {
	if h.catalog == nil {
		writeMutationError(w, http.StatusConflict, "catalog_read_only", "catalog editing requires SQLite persistence")
		return
	}
	enabled, err := strconv.ParseBool(r.FormValue("enabled"))
	if err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_enabled", "invalid enabled value")
		return
	}
	if err := h.catalog.SetProviderEnabled(r.Context(), r.FormValue("provider_id"), enabled); err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) testProvider(w http.ResponseWriter, r *http.Request) {
	providerID := strings.TrimSpace(r.FormValue("provider_id"))
	if providerID == "" {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", "provider_id is required")
		return
	}
	snapshot := h.snapshot
	if h.catalog != nil {
		loaded, err := h.catalog.Load(r.Context())
		if err != nil {
			writeMutationError(w, http.StatusInternalServerError, "catalog_unavailable", "failed to load catalog")
			return
		}
		snapshot = loaded
	}
	var targetURL string
	for _, p := range snapshot.Providers {
		if p.ID == providerID {
			targetURL = p.BaseURL
			break
		}
	}
	if targetURL == "" {
		writeMutationError(w, http.StatusNotFound, "provider_not_found", fmt.Sprintf("provider %q not found", providerID))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, targetURL, nil)
	if err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_url", err.Error())
		return
	}
	start := time.Now()
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	elapsed := time.Since(start).Round(time.Millisecond)
	if err != nil {
		writeMutationError(w, http.StatusBadGateway, "probe_failed", fmt.Sprintf("%s unreachable (%s): %v", providerID, elapsed, err))
		return
	}
	_ = resp.Body.Close()
	writeMutationSuccess(w, fmt.Sprintf("Provider %s reachable — HTTP %d in %s", providerID, resp.StatusCode, elapsed))
}

func (h *manageableAdminHandler) setAPIKey(w http.ResponseWriter, r *http.Request) {
	if h.credentials == nil || !h.credentials.Editable() {
		writeMutationError(w, http.StatusConflict, "credentials_read_only", "credential editing requires encrypted SQLite credentials")
		return
	}
	if err := h.credentials.SetAPIKey(r.Context(), r.FormValue("provider_id"), r.FormValue("api_key")); err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) deleteAPIKey(w http.ResponseWriter, r *http.Request) {
	if h.credentials == nil || !h.credentials.Editable() {
		writeMutationError(w, http.StatusConflict, "credentials_read_only", "credential editing requires encrypted SQLite credentials")
		return
	}
	if err := h.credentials.DeleteAPIKey(r.Context(), r.FormValue("provider_id")); err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	mutationOK(w)
}
