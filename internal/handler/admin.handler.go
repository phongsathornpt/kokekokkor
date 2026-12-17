package handler

// admin.handler.go — Admin/OAuth/server/auth edge surfaces.
import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/pkg/middleware"
)

var ErrTokenNotFound = errors.New("OAuth token not found")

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

//go:embed assets/* templates/*.html
var adminEmbeddedFS embed.FS

var (
	adminTemplate           = template.Must(template.ParseFS(adminEmbeddedFS, "templates/admin.html"))
	loginTemplate           = template.Must(template.ParseFS(adminEmbeddedFS, "templates/login.html"))
	mutationSuccessTemplate = template.Must(template.ParseFS(adminEmbeddedFS, "templates/mutation_success.html"))
	mutationErrorTemplate   = template.Must(template.ParseFS(adminEmbeddedFS, "templates/mutation_error.html"))
	adminAssetsHandler      = func() http.Handler {
		sub, err := fs.Sub(adminEmbeddedFS, "assets")
		if err != nil {
			panic(err)
		}
		return http.StripPrefix("/admin/assets/", http.FileServer(http.FS(sub)))
	}()
)

type manageableAdminHandler struct {
	snapshot       domaincatalog.Snapshot
	catalog        CatalogEditor
	credentials    CredentialEditor
	tokens         TokenStore
	oauthProviders map[string]struct{}
	mitm           MITMAdmin
	template       *template.Template
}

type pageData struct {
	ActiveSection      string
	BuildVersion       string
	GoVersion          string
	Providers          []providerView
	Defaults           []defaultView
	Routes             []routeView
	CSRF               string
	Editable           bool
	CredentialEditable bool
	ProviderTotal      int
	ProviderEnabled    int
	DefaultSet         int
	DefaultTotal       int
	RouteTotal         int
	KeyConfigured      int
	OAuthConnected     int
	MITMConfigured     bool
	MITM               mitmView
}

type mitmView struct {
	Running         bool
	ListenAddr      string
	CertExists      bool
	CertTrusted     bool
	CertPath        string
	CertFingerprint string
	IsAdmin         bool
	Tools           []mitmToolView
	Dumps           []mitmDumpEntry
}

type mitmDumpEntry struct {
	Name    string
	Size    int64
	Preview string
}

type mitmAliasEntry struct {
	Alias  string
	Target string
}

type mitmToolView struct {
	ID            string
	Name          string
	Description   string
	Hosts         []string
	DefaultModels []string
	Aliases       []mitmAliasEntry
	DNSActive     bool
	AliasSpec     string
}

type providerView struct {
	ID             string
	Protocol       string
	BaseURL        string
	Enabled        bool
	OAuthAvailable bool
	OAuthConnected bool
	APIKey         bool
}

type defaultView struct {
	Protocol   string
	ProviderID string
}

type routeView struct {
	Model      string
	Targets    []string
	TargetSpec string
}

func NewManageable(snapshot domaincatalog.Snapshot, catalog CatalogEditor, credentials CredentialEditor, tokens TokenStore, oauthProviderIDs []string, mitmAdmins ...MITMAdmin) (http.Handler, error) {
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
	return &manageableAdminHandler{snapshot: snapshot, catalog: catalog, credentials: credentials, tokens: tokens, oauthProviders: providers, mitm: mitmAdmin, template: adminTemplate}, nil
}

func (h *manageableAdminHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(r.URL.Path, "/admin/assets/"):
		w.Header().Set("Cache-Control", "private, max-age=86400")
		adminAssetsHandler.ServeHTTP(w, r)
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
	data, err := h.view(r.Context(), section)
	if err != nil {
		http.Error(w, "admin state unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = h.template.Execute(w, data)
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

func writeMutationSuccess(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = mutationSuccessTemplate.Execute(w, struct{ Message string }{Message: message})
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

func (h *manageableAdminHandler) mitmStart(w http.ResponseWriter, r *http.Request) {
	if h.mitm == nil {
		writeMutationError(w, http.StatusConflict, "mitm_unavailable", "MITM subsystem is not configured")
		return
	}
	if err := h.mitm.Start(r.Context()); err != nil {
		writeMutationError(w, http.StatusBadRequest, "mitm_start_failed", err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) mitmStop(w http.ResponseWriter, r *http.Request) {
	if h.mitm == nil {
		writeMutationError(w, http.StatusConflict, "mitm_unavailable", "MITM subsystem is not configured")
		return
	}
	if err := h.mitm.Stop(r.Context()); err != nil {
		writeMutationError(w, http.StatusBadRequest, "mitm_stop_failed", err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) mitmTrustCert(w http.ResponseWriter, r *http.Request) {
	if h.mitm == nil {
		writeMutationError(w, http.StatusConflict, "mitm_unavailable", "MITM subsystem is not configured")
		return
	}
	if err := h.mitm.TrustCert(r.Context()); err != nil {
		writeMutationError(w, http.StatusBadRequest, "mitm_trust_failed", err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) mitmDNSEnable(w http.ResponseWriter, r *http.Request) {
	if h.mitm == nil {
		writeMutationError(w, http.StatusConflict, "mitm_unavailable", "MITM subsystem is not configured")
		return
	}
	tool := domainmitm.Tool(strings.TrimSpace(r.FormValue("tool")))
	if err := h.mitm.EnableToolDNS(r.Context(), tool); err != nil {
		writeMutationError(w, http.StatusBadRequest, "mitm_dns_failed", err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) mitmDNSDisable(w http.ResponseWriter, r *http.Request) {
	if h.mitm == nil {
		writeMutationError(w, http.StatusConflict, "mitm_unavailable", "MITM subsystem is not configured")
		return
	}
	tool := domainmitm.Tool(strings.TrimSpace(r.FormValue("tool")))
	if err := h.mitm.DisableToolDNS(r.Context(), tool); err != nil {
		writeMutationError(w, http.StatusBadRequest, "mitm_dns_failed", err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) mitmDownloadRootCA(w http.ResponseWriter, r *http.Request) {
	if h.mitm == nil {
		http.NotFound(w, r)
		return
	}
	st := h.mitm.Status(r.Context())
	if !st.CertExists || st.CertPath == "" {
		http.NotFound(w, r)
		return
	}
	raw, err := os.ReadFile(st.CertPath)
	if err != nil {
		http.Error(w, "root CA unavailable", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/x-x509-ca-cert")
	w.Header().Set("Content-Disposition", `attachment; filename="kokekokkor-root-ca.crt"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (h *manageableAdminHandler) mitmAddAlias(w http.ResponseWriter, r *http.Request) {
	if h.mitm == nil {
		writeMutationError(w, http.StatusConflict, "mitm_unavailable", "MITM subsystem is not configured")
		return
	}
	tool := domainmitm.Tool(strings.TrimSpace(r.FormValue("tool")))
	alias := strings.TrimSpace(r.FormValue("alias"))
	target := strings.TrimSpace(r.FormValue("target"))
	if alias == "" || target == "" {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", "alias and target are required")
		return
	}
	all, err := h.mitm.AllAliases(r.Context())
	if err != nil {
		writeMutationError(w, http.StatusInternalServerError, "mitm_alias_failed", err.Error())
		return
	}
	next := make(map[string]string, len(all[tool])+1)
	for k, v := range all[tool] {
		next[k] = v
	}
	next[alias] = target
	if err := h.mitm.SetAliases(r.Context(), tool, next); err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) mitmDeleteAlias(w http.ResponseWriter, r *http.Request) {
	if h.mitm == nil {
		writeMutationError(w, http.StatusConflict, "mitm_unavailable", "MITM subsystem is not configured")
		return
	}
	tool := domainmitm.Tool(strings.TrimSpace(r.FormValue("tool")))
	alias := strings.TrimSpace(r.FormValue("alias"))
	all, err := h.mitm.AllAliases(r.Context())
	if err != nil {
		writeMutationError(w, http.StatusInternalServerError, "mitm_alias_failed", err.Error())
		return
	}
	next := make(map[string]string, len(all[tool]))
	for k, v := range all[tool] {
		if k != alias {
			next[k] = v
		}
	}
	if err := h.mitm.SetAliases(r.Context(), tool, next); err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) mitmSetAliases(w http.ResponseWriter, r *http.Request) {
	if h.mitm == nil {
		writeMutationError(w, http.StatusConflict, "mitm_unavailable", "MITM subsystem is not configured")
		return
	}
	tool := domainmitm.Tool(strings.TrimSpace(r.FormValue("tool")))
	mappings, err := parseMITMAliases(r.FormValue("aliases"))
	if err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := h.mitm.SetAliases(r.Context(), tool, mappings); err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	mutationOK(w)
}

func parseMITMAliases(raw string) (map[string]string, error) {
	mappings := make(map[string]string)
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("alias line %q must be in alias=target_model format", line)
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k != "" && v != "" {
			mappings[k] = v
		}
	}
	return mappings, nil
}

func mutationOK(w http.ResponseWriter) {
	w.Header().Set("HX-Refresh", "true")
	w.WriteHeader(http.StatusNoContent)
}

// created answers a resource-creating mutation. htmx gets the 204 + HX-Refresh
// encoding it needs (204 is in htmx's noSwap list, so HX-Refresh drives the
// reload); a client that is not htmx gets the RFC 9110 answer for a create so
// this is distinguishable from an idempotent update.
func created(w http.ResponseWriter, r *http.Request, location string) {
	if r.Header.Get("HX-Request") != "" {
		mutationOK(w)
		return
	}
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusCreated)
}

func writeMutationError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = mutationErrorTemplate.Execute(w, struct {
		Code    string
		Message string
	}{Code: code, Message: message})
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

func (h *manageableAdminHandler) view(ctx context.Context, section string) (pageData, error) {
	snapshot := h.snapshot
	if h.catalog != nil {
		loaded, err := h.catalog.Load(ctx)
		if err != nil {
			return pageData{}, err
		}
		snapshot = loaded
	}
	buildVer := "devel"
	goVer := runtime.Version()
	if info, ok := debug.ReadBuildInfo(); ok {
		if info.Main.Version != "" {
			buildVer = info.Main.Version
		}
		if info.GoVersion != "" {
			goVer = info.GoVersion
		}
	}
	data := pageData{
		ActiveSection:      section,
		BuildVersion:       buildVer,
		GoVersion:          goVer,
		Providers:          make([]providerView, 0, len(snapshot.Providers)),
		Defaults:           make([]defaultView, 0, 3),
		Routes:             make([]routeView, 0, len(snapshot.Routes)),
		CSRF:               AdminCSRFToken(ctx),
		Editable:           h.catalog != nil,
		CredentialEditable: h.credentials != nil && h.credentials.Editable(),
	}
	for _, item := range snapshot.Providers {
		_, oauthAvailable := h.oauthProviders[item.ID]
		connected := false
		if oauthAvailable && h.tokens != nil {
			_, err := h.tokens.Get(ctx, item.ID)
			switch {
			case err == nil:
				connected = true
			case errors.Is(err, ErrTokenNotFound):
			default:
				return pageData{}, err
			}
		}
		data.Providers = append(data.Providers, providerView{
			ID: item.ID, Protocol: string(item.Protocol), BaseURL: item.BaseURL, Enabled: item.Enabled,
			OAuthAvailable: oauthAvailable, OAuthConnected: connected, APIKey: h.credentials.HasAPIKey(item.ID),
		})
	}
	sort.Slice(data.Providers, func(i, j int) bool { return data.Providers[i].ID < data.Providers[j].ID })
	for _, protocolName := range []provider.Protocol{provider.ProtocolOpenAI, provider.ProtocolAnthropic, provider.ProtocolGemini} {
		data.Defaults = append(data.Defaults, defaultView{Protocol: string(protocolName), ProviderID: snapshot.Defaults[protocolName]})
	}
	for model, targets := range snapshot.Routes {
		view := routeView{Model: model, Targets: make([]string, 0, len(targets))}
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
		data.Routes = append(data.Routes, view)
	}
	sort.Slice(data.Routes, func(i, j int) bool { return data.Routes[i].Model < data.Routes[j].Model })
	data.ProviderTotal = len(data.Providers)
	for _, item := range data.Providers {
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
	data.DefaultTotal = len(data.Defaults)
	for _, item := range data.Defaults {
		if item.ProviderID != "" {
			data.DefaultSet++
		}
	}
	data.RouteTotal = len(data.Routes)
	if h.mitm != nil {
		data.MITMConfigured = true
		st := h.mitm.Status(ctx)
		allAliases, err := h.mitm.AllAliases(ctx)
		if err != nil {
			return pageData{}, err
		}
		mv := mitmView{
			Running:         st.Running,
			ListenAddr:      st.ListenAddr,
			CertExists:      st.CertExists,
			CertTrusted:     st.CertTrusted,
			CertPath:        st.CertPath,
			CertFingerprint: readCertSHA1(st.CertPath),
			IsAdmin:         st.IsAdmin,
			Dumps:           readRecentMITMDumps(st.CertPath),
		}
		for _, info := range h.mitm.Tools() {
			aliasMap := allAliases[info.ID]
			keys := make([]string, 0, len(aliasMap))
			for k := range aliasMap {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			lines := make([]string, 0, len(keys))
			entries := make([]mitmAliasEntry, 0, len(keys))
			for _, k := range keys {
				lines = append(lines, k+"="+aliasMap[k])
				entries = append(entries, mitmAliasEntry{Alias: k, Target: aliasMap[k]})
			}
			mv.Tools = append(mv.Tools, mitmToolView{
				ID:            string(info.ID),
				Name:          info.Name,
				Description:   info.Description,
				Hosts:         info.Hosts,
				DefaultModels: info.DefaultModels,
				Aliases:       entries,
				DNSActive:     st.DNSStatus[info.ID],
				AliasSpec:     strings.Join(lines, "\n"),
			})
		}
		data.MITM = mv
	}
	return data, nil
}

func readCertSHA1(certPath string) string {
	if certPath == "" {
		return ""
	}
	raw, err := os.ReadFile(certPath)
	if err != nil {
		return ""
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return ""
	}
	sum := sha1.Sum(block.Bytes)
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func readRecentMITMDumps(certPath string) []mitmDumpEntry {
	if certPath == "" {
		return nil
	}
	// certPath is <dataDir>/mitm/rootCA.crt; dumps live in <dataDir>/logs/mitm.
	dumpDir := filepath.Join(filepath.Dir(filepath.Dir(certPath)), "logs", "mitm")
	entries, err := os.ReadDir(dumpDir)
	if err != nil {
		return nil
	}
	var files []os.DirEntry
	for _, e := range entries {
		if !e.IsDir() {
			files = append(files, e)
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name() > files[j].Name() })
	if len(files) > 10 {
		files = files[:10]
	}
	out := make([]mitmDumpEntry, 0, len(files))
	for _, f := range files {
		info, err := f.Info()
		if err != nil {
			continue
		}
		raw, _ := os.ReadFile(filepath.Join(dumpDir, f.Name()))
		preview := truncateUTF8(string(raw), 400)
		out = append(out, mitmDumpEntry{
			Name:    f.Name(),
			Size:    info.Size(),
			Preview: preview,
		})
	}
	return out
}

func truncateUTF8(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for idx := range s {
		if count == maxRunes {
			return s[:idx] + "..."
		}
		count++
	}
	return s
}

const adminSessionCookie = "kokekokkor_admin_session"
const maxAdminFormBodyBytes = 1 << 20
const maxAdminSessions = 64
const adminContentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'; object-src 'none'"

type sessionContextKey struct{}

type adminSession struct {
	CSRF      string
	ExpiresAt time.Time
}

// loginFailure tracks failed admin password attempts for one client address.
// The counter resets once resetAt passes, so a bounded burst of typo-ridden
// logins never locks an operator out for longer than the window.
type loginFailure struct {
	count   int
	resetAt time.Time
}

type SessionAuth struct {
	password   string
	ttl        time.Duration
	next       http.Handler
	now        func() time.Time
	mu         sync.Mutex
	mutationMu sync.Mutex
	sessions   map[string]adminSession
	// loginsSinceSweep amortizes the O(n) expiry scan across logins.
	loginsSinceSweep int
	// failures throttles password guessing per client address; the map is
	// bounded so a spoofed-address flood cannot grow it without limit.
	failures          map[string]loginFailure
	failuresSinceScan int
}

const (
	adminSessionSweepInterval = 16
	// adminLoginFailureLimit is the number of failed passwords tolerated per
	// client address inside adminLoginFailureWindow before responses become
	// 429 with a Retry-After, so brute-force guessing cannot proceed at full
	// request rate.
	adminLoginFailureLimit  = 5
	adminLoginFailureWindow = 15 * time.Minute
	// maxAdminLoginFailures bounds throttle bookkeeping memory; one entry is a
	// single address string plus two small values.
	maxAdminLoginFailures = 4096
	// adminFailureScanInterval amortizes the O(n) throttle pruning pass.
	adminFailureScanInterval = 32
)

func NewSessionAuth(password string, ttl time.Duration, next http.Handler) *SessionAuth {
	return &SessionAuth{
		password: password,
		ttl:      ttl,
		next:     next,
		now:      time.Now,
		sessions: make(map[string]adminSession),
		failures: make(map[string]loginFailure),
	}
}

func (a *SessionAuth) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setAdminSecurityHeaders(w.Header())

	if r.URL.Path == "/admin/login" {
		switch r.Method {
		case http.MethodGet:
			a.renderLogin(w, http.StatusOK, "")
		case http.MethodPost:
			a.login(w, r)
		default:
			writeMethodNotAllowed(w, "GET, HEAD, POST")
		}
		return
	}

	token, session, ok := a.session(r)
	if !ok {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		} else {
			http.Error(w, "admin authentication required", http.StatusUnauthorized)
		}
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if !parseAdminForm(w, r) {
			return
		}
	}

	if r.URL.Path == "/admin/logout" {
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, "POST")
			return
		}
		if !csrfEqual(r, session.CSRF) {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		a.mu.Lock()
		delete(a.sessions, token)
		a.mu.Unlock()
		a.clearCookie(w, r)
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead && !csrfEqual(r, session.CSRF) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}

	ctx := context.WithValue(r.Context(), sessionContextKey{}, session.CSRF)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		a.mutationMu.Lock()
		defer a.mutationMu.Unlock()
	}
	a.next.ServeHTTP(w, r.WithContext(ctx))
}

func AdminCSRFToken(ctx context.Context) string {
	value, _ := ctx.Value(sessionContextKey{}).(string)
	return value
}

func (a *SessionAuth) login(w http.ResponseWriter, r *http.Request) {
	if !parseAdminForm(w, r) {
		return
	}
	now := a.now().UTC()
	address := clientAddress(r)
	if retryAfter, throttled := a.throttle(address, now); throttled {
		a.renderThrottled(w, retryAfter)
		return
	}
	password := r.Form.Get("password")
	if !secretEqual(password, a.password) {
		if retryAfter, blocked := a.recordFailure(address, now); blocked {
			a.renderThrottled(w, retryAfter)
			return
		}
		a.renderLogin(w, http.StatusUnauthorized, "invalid password")
		return
	}
	a.clearFailures(address)
	token, err := randomToken(32)
	if err != nil {
		http.Error(w, "session unavailable", http.StatusInternalServerError)
		return
	}
	csrf, err := randomToken(24)
	if err != nil {
		http.Error(w, "session unavailable", http.StatusInternalServerError)
		return
	}
	expires := now.Add(a.ttl)
	a.mu.Lock()
	a.loginsSinceSweep++
	if a.loginsSinceSweep >= adminSessionSweepInterval || len(a.sessions) >= maxAdminSessions {
		a.pruneLocked(now)
		a.loginsSinceSweep = 0
	}
	if len(a.sessions) >= maxAdminSessions {
		a.evictOldestLocked()
	}
	a.sessions[token] = adminSession{CSRF: csrf, ExpiresAt: expires}
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookie,
		Value:    token,
		Path:     "/admin",
		HttpOnly: true,
		Secure:   requestIsHTTPS(r),
		SameSite: http.SameSiteStrictMode,
		Expires:  expires,
		MaxAge:   int(a.ttl.Seconds()),
	})
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

func (a *SessionAuth) session(r *http.Request) (string, adminSession, bool) {
	cookie, err := r.Cookie(adminSessionCookie)
	if err != nil || cookie.Value == "" {
		return "", adminSession{}, false
	}
	now := a.now().UTC()
	a.mu.Lock()
	defer a.mu.Unlock()
	session, ok := a.sessions[cookie.Value]
	if !ok || !session.ExpiresAt.After(now) {
		delete(a.sessions, cookie.Value)
		return "", adminSession{}, false
	}
	return cookie.Value, session, true
}

// throttle reports whether address is currently barred from attempting a
// password and, if so, how long the caller should wait before retrying.
func (a *SessionAuth) throttle(address string, now time.Time) (time.Duration, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	failure, ok := a.failures[address]
	if !ok || failure.count < adminLoginFailureLimit {
		return 0, false
	}
	if !failure.resetAt.After(now) {
		delete(a.failures, address)
		return 0, false
	}
	return failure.resetAt.Sub(now), true
}

// recordFailure counts one wrong password and reports whether the caller has
// now exhausted the allowance inside the current window.
func (a *SessionAuth) recordFailure(address string, now time.Time) (time.Duration, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failuresSinceScan++
	if a.failuresSinceScan >= adminFailureScanInterval || len(a.failures) >= maxAdminLoginFailures {
		a.pruneFailuresLocked(now)
		a.failuresSinceScan = 0
	}
	failure, ok := a.failures[address]
	if !ok || !failure.resetAt.After(now) {
		failure = loginFailure{resetAt: now.Add(adminLoginFailureWindow)}
	}
	failure.count++
	if len(a.failures) < maxAdminLoginFailures || ok {
		a.failures[address] = failure
	}
	if failure.count < adminLoginFailureLimit {
		return 0, false
	}
	return failure.resetAt.Sub(now), true
}

// clearFailures drops the counter for a successful login so a legitimate
// operator is never penalised for earlier typos.
func (a *SessionAuth) clearFailures(address string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.failures, address)
}

func (a *SessionAuth) pruneFailuresLocked(now time.Time) {
	for address, failure := range a.failures {
		if !failure.resetAt.After(now) {
			delete(a.failures, address)
		}
	}
	// Still at the cap after dropping expired entries: evict arbitrary
	// survivors rather than grow without bound. Expired-then-oldest ordering is
	// not worth an O(n log n) sort on the login path.
	for address := range a.failures {
		if len(a.failures) < maxAdminLoginFailures {
			break
		}
		delete(a.failures, address)
	}
}

func (a *SessionAuth) renderThrottled(w http.ResponseWriter, retryAfter time.Duration) {
	seconds := int(retryAfter.Seconds())
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	a.renderLogin(w, http.StatusTooManyRequests, "too many failed sign-in attempts; try again later")
}

// clientAddress keys the login throttle. RemoteAddr is used as-is (host part
// only): trusting X-Forwarded-For would let a client choose its own bucket and
// bypass the throttle entirely.
func clientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *SessionAuth) pruneLocked(now time.Time) {
	for token, session := range a.sessions {
		if !session.ExpiresAt.After(now) {
			delete(a.sessions, token)
		}
	}
}

func (a *SessionAuth) evictOldestLocked() {
	oldestToken := ""
	var oldest adminSession
	for token, session := range a.sessions {
		if oldestToken == "" || session.ExpiresAt.Before(oldest.ExpiresAt) || (session.ExpiresAt.Equal(oldest.ExpiresAt) && token < oldestToken) {
			oldestToken = token
			oldest = session
		}
	}
	if oldestToken != "" {
		delete(a.sessions, oldestToken)
	}
}

func (a *SessionAuth) clearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookie,
		Value:    "",
		Path:     "/admin",
		HttpOnly: true,
		Secure:   requestIsHTTPS(r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

func (a *SessionAuth) renderLogin(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = loginTemplate.Execute(w, struct{ Message string }{Message: message})
}

func setAdminSecurityHeaders(header http.Header) {
	header.Set("Content-Security-Policy", adminContentSecurityPolicy)
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
}

func parseAdminForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "admin request body too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "invalid admin form", http.StatusBadRequest)
		}
		return false
	}
	return true
}

func csrfEqual(r *http.Request, expected string) bool {
	got := r.Header.Get("X-CSRF-Token")
	if got == "" {
		got = r.FormValue("csrf_token")
	}
	return secretEqual(got, expected)
}

func secretEqual(got, expected string) bool {
	if got == "" || expected == "" || len(got) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func randomToken(size int) (string, error) {
	buffer := make([]byte, size)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

func requestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

// Authenticator scopes already-wired protocol handlers behind gateway auth.
type Authenticator interface {
	WrapBearer(http.Handler) http.Handler
	WrapAnthropic(http.Handler) http.Handler
	WrapGemini(http.Handler) http.Handler
}

// StdAuthenticator is the gateway-key authenticator used by the flat router.
type StdAuthenticator struct {
	Key string
}

func (a StdAuthenticator) WrapBearer(next http.Handler) http.Handler {
	return middleware.BearerAuth(a.Key, next)
}

func (a StdAuthenticator) WrapAnthropic(next http.Handler) http.Handler {
	return middleware.AnthropicKeyAuth(a.Key, next)
}

func (a StdAuthenticator) WrapGemini(next http.Handler) http.Handler {
	return middleware.GeminiKeyAuth(a.Key, next)
}

// Logger exposes structured logging to the flat handler layer.
type Logger interface {
	Slog() *slog.Logger
}

const (
	defaultTokenRequestTimeout = 15 * time.Second
	maxOAuthErrorBodyBytes     = 16 << 10
	maxOAuthTokenBodyBytes     = 1 << 20
)

type Exchanger struct {
	client      *http.Client
	now         func() time.Time
	antigravity antigravityOAuthEndpoints
}

func NewExchanger(client *http.Client) *Exchanger {
	if client == nil {
		client = &http.Client{Timeout: defaultTokenRequestTimeout}
	}
	return &Exchanger{client: client, now: time.Now}
}

func (e *Exchanger) Exchange(ctx context.Context, provider domainoauth.Provider, request dto.ExchangeRequest) (domainoauth.TokenSet, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {provider.ClientID},
		"code":          {request.Code},
		"code_verifier": {request.CodeVerifier},
		"redirect_uri":  {request.RedirectURI},
	}
	if provider.ClientSecret != "" {
		form.Set("client_secret", provider.ClientSecret)
	}
	tokens, err := e.exchangeForm(ctx, provider.TokenURL, form)
	if err != nil {
		return domainoauth.TokenSet{}, err
	}
	if provider.PostExchangeKind == "antigravity" {
		tokens = e.enrichAntigravity(ctx, tokens)
	}
	return tokens, nil
}

func (e *Exchanger) Refresh(ctx context.Context, provider domainoauth.Provider, current domainoauth.TokenSet) (domainoauth.TokenSet, error) {
	if strings.TrimSpace(current.RefreshToken) == "" {
		return domainoauth.TokenSet{}, fmt.Errorf("OAuth refresh token must not be empty")
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {provider.ClientID},
		"refresh_token": {current.RefreshToken},
	}
	if provider.ClientSecret != "" {
		form.Set("client_secret", provider.ClientSecret)
	}
	tokens, err := e.exchangeForm(ctx, provider.TokenURL, form)
	if err != nil {
		return domainoauth.TokenSet{}, err
	}
	if tokens.Email == "" {
		tokens.Email = current.Email
	}
	if tokens.ProjectID == "" {
		tokens.ProjectID = current.ProjectID
	}
	return tokens, nil
}

func (e *Exchanger) exchangeForm(ctx context.Context, tokenURL string, form url.Values) (domainoauth.TokenSet, error) {
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return domainoauth.TokenSet{}, fmt.Errorf("build OAuth token request: %w", err)
	}
	httpRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	httpRequest.Header.Set("Accept", "application/json")

	response, err := e.client.Do(httpRequest)
	if err != nil {
		return domainoauth.TokenSet{}, fmt.Errorf("OAuth token request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return domainoauth.TokenSet{}, tokenEndpointError(response.StatusCode, response.Body)
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, maxOAuthTokenBodyBytes+1))
	if err != nil {
		return domainoauth.TokenSet{}, fmt.Errorf("read OAuth token response: %w", err)
	}
	if len(body) > maxOAuthTokenBodyBytes {
		return domainoauth.TokenSet{}, fmt.Errorf("OAuth token response exceeds %d byte limit", maxOAuthTokenBodyBytes)
	}

	var payload struct {
		AccessToken  string          `json:"access_token"`
		RefreshToken string          `json:"refresh_token"`
		TokenType    string          `json:"token_type"`
		Scope        string          `json:"scope"`
		ExpiresIn    json.RawMessage `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return domainoauth.TokenSet{}, fmt.Errorf("decode OAuth token response: %w", err)
	}

	tokens := domainoauth.TokenSet{
		AccessToken:  strings.TrimSpace(payload.AccessToken),
		RefreshToken: strings.TrimSpace(payload.RefreshToken),
		TokenType:    strings.TrimSpace(payload.TokenType),
		Scope:        strings.TrimSpace(payload.Scope),
	}
	if seconds, ok := parseExpiresIn(payload.ExpiresIn); ok && seconds > 0 {
		tokens.ExpiresAt = e.now().UTC().Add(time.Duration(seconds) * time.Second)
	}
	return tokens, nil
}

func tokenEndpointError(status int, body io.Reader) error {
	var payload struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(body, maxOAuthErrorBodyBytes)).Decode(&payload)
	if code := safeOAuthErrorCode(payload.Error); code != "" {
		return fmt.Errorf("OAuth token endpoint returned %d (%s)", status, code)
	}
	return fmt.Errorf("OAuth token endpoint returned %d", status)
}

func safeOAuthErrorCode(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 64 {
		return ""
	}
	for _, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' {
			continue
		}
		return ""
	}
	return value
}

func parseExpiresIn(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	var integer int64
	if err := json.Unmarshal(raw, &integer); err == nil {
		return integer, true
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return 0, false
	}
	integer, err := strconv.ParseInt(text, 10, 64)
	return integer, err == nil
}

type OAuthService interface {
	Begin(context.Context, domainoauth.Provider, string) (domainoauth.Authorization, error)
	Complete(context.Context, domainoauth.Provider, string, string, string) (domainoauth.TokenSet, error)
}

type oauthCallbackHandler struct {
	service       OAuthService
	providers     map[string]domainoauth.Provider
	publicBaseURL string
	logger        *slog.Logger
}

func NewWithLogger(service OAuthService, providers map[string]domainoauth.Provider, publicBaseURL string, logger *slog.Logger) (http.Handler, error) {
	if service == nil {
		return nil, fmt.Errorf("OAuth service is not configured")
	}
	if logger == nil {
		logger = slog.Default()
	}
	base, err := url.Parse(strings.TrimRight(publicBaseURL, "/"))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("OAuth public base URL must be absolute")
	}
	if base.Scheme != "https" && !(base.Scheme == "http" && loopback(base.Hostname())) {
		return nil, fmt.Errorf("OAuth public base URL must use HTTPS except for loopback hosts")
	}
	copyProviders := make(map[string]domainoauth.Provider, len(providers))
	for id, provider := range providers {
		copyProviders[id] = provider
	}
	return &oauthCallbackHandler{service: service, providers: copyProviders, publicBaseURL: strings.TrimRight(base.String(), "/"), logger: logger}, nil
}

func (h *oauthCallbackHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// OAuth start/callback responses carry one-time authorization state and must
	// never be stored by a shared cache.
	w.Header().Set("Cache-Control", "no-store")
	providerID := r.PathValue("provider")
	provider, ok := h.providers[providerID]
	if !ok {
		writeError(w, http.StatusNotFound, "unknown OAuth provider")
		return
	}
	if strings.HasSuffix(r.URL.Path, "/start") {
		h.start(w, r, providerID, provider)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/callback") {
		h.callback(w, r, providerID, provider)
		return
	}
	writeError(w, http.StatusNotFound, "OAuth endpoint not found")
}

func (h *oauthCallbackHandler) start(w http.ResponseWriter, r *http.Request, providerID string, provider domainoauth.Provider) {
	authorization, err := h.service.Begin(r.Context(), provider, h.callbackURL(providerID))
	if err != nil {
		h.logFailure(r, providerID, "start", err)
		writeError(w, http.StatusBadRequest, "OAuth authorization could not be started")
		return
	}
	http.Redirect(w, r, authorization.URL, http.StatusSeeOther)
}

func (h *oauthCallbackHandler) callback(w http.ResponseWriter, r *http.Request, providerID string, provider domainoauth.Provider) {
	if r.URL.Query().Get("error") != "" {
		writeError(w, http.StatusBadRequest, "OAuth provider rejected the authorization request")
		return
	}
	tokens, err := h.service.Complete(r.Context(), provider, r.URL.Query().Get("state"), r.URL.Query().Get("code"), h.callbackURL(providerID))
	if err != nil {
		h.logFailure(r, providerID, "callback", err)
		writeError(w, http.StatusBadRequest, "OAuth authorization could not be completed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	res := map[string]string{"status": "connected", "provider": providerID}
	if tokens.Email != "" {
		res["email"] = tokens.Email
	}
	if tokens.ProjectID != "" {
		res["project_id"] = tokens.ProjectID
	}
	_ = json.NewEncoder(w).Encode(res)
}

func (h *oauthCallbackHandler) logFailure(r *http.Request, providerID, operation string, err error) {
	h.logger.Warn("OAuth request failed",
		"provider", providerID,
		"operation", operation,
		"request_id", r.Header.Get("X-Request-ID"),
		"error", err,
	)
}

func (h *oauthCallbackHandler) callbackURL(providerID string) string {
	return h.publicBaseURL + "/oauth/" + url.PathEscape(providerID) + "/callback"
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": message}})
}

// writeMethodNotAllowed answers 405 with the Allow header RFC 9110 §15.5.10
// requires, matching what the standard mux already emits elsewhere on this
// listener.
func writeMethodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

func loopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

const (
	GoogleAuthorizationURL = "https://accounts.google.com/o/oauth2/v2/auth"
	GoogleTokenURL         = "https://oauth2.googleapis.com/token"
)

func GenericProfile(options dto.ProfileOptions) (domainoauth.Provider, error) {
	provider := domainoauth.Provider{
		ID:                  strings.TrimSpace(options.ProviderID),
		ClientID:            strings.TrimSpace(options.ClientID),
		ClientSecret:        strings.TrimSpace(options.ClientSecret),
		AuthorizationURL:    strings.TrimSpace(options.AuthorizationURL),
		TokenURL:            strings.TrimSpace(options.TokenURL),
		Scopes:              append([]string(nil), options.Scopes...),
		AuthorizationParams: cloneMap(options.AuthorizationParams),
	}
	if err := provider.Validate(); err != nil {
		return domainoauth.Provider{}, fmt.Errorf("OAuth provider profile: %w", err)
	}
	return provider, nil
}

func GeminiProfile(options dto.ProfileOptions) (domainoauth.Provider, error) {
	defaults := dto.ProfileOptions{
		ProviderID:       "gemini",
		ClientID:         options.ClientID,
		AuthorizationURL: GoogleAuthorizationURL,
		TokenURL:         GoogleTokenURL,
		Scopes: []string{
			"https://www.googleapis.com/auth/cloud-platform",
			"https://www.googleapis.com/auth/generative-language.retriever",
		},
		AuthorizationParams: map[string]string{
			"access_type":            "offline",
			"include_granted_scopes": "true",
			"prompt":                 "consent",
		},
	}
	if value := strings.TrimSpace(options.ProviderID); value != "" {
		defaults.ProviderID = value
	}
	if value := strings.TrimSpace(options.AuthorizationURL); value != "" {
		defaults.AuthorizationURL = value
	}
	if value := strings.TrimSpace(options.TokenURL); value != "" {
		defaults.TokenURL = value
	}
	if len(options.Scopes) != 0 {
		defaults.Scopes = append([]string(nil), options.Scopes...)
	}
	for key, value := range options.AuthorizationParams {
		defaults.AuthorizationParams[key] = value
	}
	return GenericProfile(defaults)
}

func cloneMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	result := make(map[string]string, len(values))
	for key, value := range values {
		result[key] = value
	}
	return result
}

const maxRequestHeaderBytes = 64 << 10

// Server is the gateway HTTP listener. The route tree is built by
// internal/router (router.New) and passed in already wrapped with auth,
// request-correlation, and access-logging middleware; this type only owns
// listener-level timeouts and header bounds.
type Server struct {
	HTTP *http.Server
}

// NewServer wraps an already-built gateway handler in an http.Server. Route
// construction stays in internal/router so the route tree exists once.
func NewServer(addr string, handler http.Handler) *Server {
	return &Server{HTTP: &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    maxRequestHeaderBytes,
	}}
}
