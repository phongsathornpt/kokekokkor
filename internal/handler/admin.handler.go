package handler

// admin.handler.go — Admin/OAuth/server/auth edge surfaces.
import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/a-h/templ"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/web"
	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

var ErrTokenNotFound = domainoauth.ErrTokenNotFound

type TokenStore interface {
	Get(context.Context, string) (domainoauth.TokenSet, error)
	Delete(context.Context, string) error
}

type CatalogEditor interface {
	Load(context.Context) (domaincatalog.Snapshot, error)
	CreateProvider(context.Context, domaincatalog.Provider) error
	UpdateProvider(context.Context, string, domaincatalog.Provider) error
	DeleteProvider(context.Context, string) error
	SetProviderEnabled(context.Context, string, bool) error
	SetDefault(context.Context, provider.Protocol, string) error
	SetRoute(context.Context, string, []domaincatalog.RouteTarget) error
	DeleteRoute(context.Context, string) error
}

type CredentialEditor interface {
	HasAPIKey(string) bool
	Editable() bool
	ForgetProvider(string)
	SetAPIKey(context.Context, string, string) error
	DeleteAPIKey(context.Context, string) error
}

type staticCredentialStatus map[string]bool

func (s staticCredentialStatus) HasAPIKey(providerID string) bool { return s[providerID] }
func (staticCredentialStatus) Editable() bool                     { return false }
func (staticCredentialStatus) ForgetProvider(string)              {}
func (staticCredentialStatus) SetAPIKey(context.Context, string, string) error {
	return fmt.Errorf("credential editing is not configured")
}
func (staticCredentialStatus) DeleteAPIKey(context.Context, string) error {
	return fmt.Errorf("credential editing is not configured")
}

type OAuthDeviceService interface {
	Supports(string) bool
	Start(context.Context, string, string) (domainoauth.DeviceAuthorization, error)
	Poll(context.Context, string, string, string) (domainoauth.DevicePollResult, error)
	Cancel(context.Context, string, string) error
	CancelProvider(context.Context, string) error
}

type MITMAdmin interface {
	Status(context.Context) domainmitm.Status
	AllAliases(context.Context) (map[domainmitm.Tool]map[string]string, error)
	SetAliases(context.Context, domainmitm.Tool, map[string]string) error
	Start(context.Context) error
	Stop(context.Context) error
	TrustCert(context.Context) error
	EnableToolDNS(context.Context, domainmitm.Tool) error
	DisableToolDNS(context.Context, domainmitm.Tool) error
	Tools() []domainmitm.ToolInfo
}

type manageableAdminHandler struct {
	snapshot       domaincatalog.Snapshot
	catalog        CatalogEditor
	credentials    CredentialEditor
	tokens         TokenStore
	oauthProviders map[string]struct{}
	deviceOAuth    OAuthDeviceService
	mitm           MITMAdmin
}

func NewManageable(snapshot domaincatalog.Snapshot, catalog CatalogEditor, credentials CredentialEditor, tokens TokenStore, oauthProviderIDs []string, deviceOAuth OAuthDeviceService, mitmAdmins ...MITMAdmin) (http.Handler, error) {
	if err := snapshot.Validate(); err != nil {
		return nil, err
	}
	providers := make(map[string]struct{}, len(oauthProviderIDs))
	for _, id := range oauthProviderIDs {
		providers[id] = struct{}{}
	}
	if credentials == nil {
		credentials = staticCredentialStatus(nil)
	}
	var mitmAdmin MITMAdmin
	if len(mitmAdmins) > 0 {
		mitmAdmin = mitmAdmins[0]
	}
	return &manageableAdminHandler{snapshot: snapshot, catalog: catalog, credentials: credentials, tokens: tokens, oauthProviders: providers, deviceOAuth: deviceOAuth, mitm: mitmAdmin}, nil
}

func (h *manageableAdminHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/admin/oauth/") && strings.Contains(r.URL.Path, "/device/") {
		h.deviceOAuthRoute(w, r)
		return
	}
	switch {
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(r.URL.Path, "/admin/assets/"):
		w.Header().Set("Cache-Control", "private, max-age=86400")
		web.AssetsHandler().ServeHTTP(w, r)
	case r.Method == http.MethodGet && (r.URL.Path == "/admin" || r.URL.Path == "/admin/"):
		h.renderSection(w, r, "overview")
	case r.Method == http.MethodGet && r.URL.Path == "/admin/providers":
		h.renderSection(w, r, "providers")
	case r.Method == http.MethodGet && r.URL.Path == "/admin/routes":
		h.renderSection(w, r, "routes")
	case r.Method == http.MethodGet && r.URL.Path == "/admin/mitm":
		h.renderSection(w, r, "mitm")
	case r.Method == http.MethodGet && r.URL.Path == "/admin/diagnostics":
		h.renderSection(w, r, "diagnostics")
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/admin/oauth/"):
		h.disconnect(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/providers":
		h.createProvider(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/providers/update":
		h.updateProvider(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/providers/delete":
		h.deleteProvider(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/providers/toggle":
		h.toggleProvider(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/providers/test":
		h.testProvider(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/credentials/api-key":
		h.setAPIKey(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/credentials/api-key/delete":
		h.deleteAPIKey(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/defaults":
		h.setDefault(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/routes":
		h.setRoute(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/routes/delete":
		h.deleteRoute(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/admin/mitm/root-ca.crt":
		h.mitmDownloadRootCA(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/mitm/start":
		h.mitmStart(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/mitm/stop":
		h.mitmStop(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/mitm/trust-cert":
		h.mitmTrustCert(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/mitm/dns/enable":
		h.mitmDNSEnable(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/mitm/dns/disable":
		h.mitmDNSDisable(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/mitm/aliases":
		h.mitmSetAliases(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/mitm/aliases/add":
		h.mitmAddAlias(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/mitm/aliases/delete":
		h.mitmDeleteAlias(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (h *manageableAdminHandler) renderSection(w http.ResponseWriter, r *http.Request, section string) {
	ctx := r.Context()
	snapshot, err := h.loadSnapshot(ctx)
	if err != nil {
		http.Error(w, "admin state unavailable", http.StatusInternalServerError)
		return
	}
	var mitmStatus *domainmitm.Status
	if h.mitm != nil {
		status := h.mitm.Status(ctx)
		mitmStatus = &status
	}
	chrome := buildChrome(section, AdminCSRFToken(ctx), snapshot, mitmStatus)
	var component templ.Component
	switch section {
	case "overview":
		data, buildErr := h.buildOverviewData(ctx, snapshot, mitmStatus)
		if buildErr != nil {
			http.Error(w, "admin state unavailable", http.StatusInternalServerError)
			return
		}
		component = web.AdminOverview(chrome, data)
	case "providers":
		data, buildErr := h.buildProvidersData(ctx, snapshot)
		if buildErr != nil {
			http.Error(w, "admin state unavailable", http.StatusInternalServerError)
			return
		}
		component = web.AdminProviders(chrome, data)
	case "routes":
		data, buildErr := h.buildRoutesData(ctx, snapshot)
		if buildErr != nil {
			http.Error(w, "admin state unavailable", http.StatusInternalServerError)
			return
		}
		component = web.AdminRoutes(chrome, data)
	case "mitm":
		data, buildErr := h.buildMITMData(ctx, snapshot, mitmStatus)
		if buildErr != nil {
			http.Error(w, "admin state unavailable", http.StatusInternalServerError)
			return
		}
		component = web.AdminMITM(chrome, data)
	case "diagnostics":
		component = web.AdminDiagnostics(chrome, h.buildDiagnosticsData(ctx, mitmStatus))
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = component.Render(ctx, w)
}

func (h *manageableAdminHandler) loadSnapshot(ctx context.Context) (domaincatalog.Snapshot, error) {
	if h.catalog == nil {
		return h.snapshot, nil
	}
	return h.catalog.Load(ctx)
}

func buildChrome(section, csrf string, snapshot domaincatalog.Snapshot, mitmStatus *domainmitm.Status) model.Chrome {
	chrome := model.Chrome{
		ActiveSection: section,
		CSRF:          csrf,
		ProviderTotal: len(snapshot.Providers),
		RouteTotal:    len(snapshot.Routes),
	}
	for _, item := range snapshot.Providers {
		if item.Enabled {
			chrome.ProviderEnabled++
		}
	}
	if mitmStatus != nil {
		chrome.MITMConfigured = true
		chrome.MITMRunning = mitmStatus.Running
	}
	return chrome
}
