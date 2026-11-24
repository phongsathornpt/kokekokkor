package handler

// admin.handler.go — Admin/OAuth/server/auth edge surfaces + fiber adapter.
import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/adaptor"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/pkg/middleware"
	"html/template"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- from admin.go ----
// AdminHandler is the already-wired HTMX admin dashboard surface.
type AdminHandler struct {
	Handler http.Handler
}

// OAuthHandler is the already-wired OAuth callback handler surface.
type OAuthHandler struct {
	Handler http.Handler
}

// ---- from admin_handler.go ----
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

type manageableAdminHandler struct {
	snapshot       domaincatalog.Snapshot
	catalog        CatalogEditor
	credentials    CredentialEditor
	tokens         TokenStore
	oauthProviders map[string]struct{}
	template       *template.Template
}

type pageData struct {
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

func NewManageable(snapshot domaincatalog.Snapshot, catalog CatalogEditor, credentials CredentialEditor, tokens TokenStore, oauthProviderIDs []string) (http.Handler, error) {
	return newManageableHandler(snapshot, catalog, credentials, tokens, oauthProviderIDs)
}

func newManageableHandler(snapshot domaincatalog.Snapshot, catalog CatalogEditor, credentials CredentialEditor, tokens TokenStore, oauthProviderIDs []string) (*manageableAdminHandler, error) {
	if err := snapshot.Validate(); err != nil {
		return nil, err
	}
	tmpl, err := template.New("admin").Parse(adminTemplate)
	if err != nil {
		return nil, fmt.Errorf("parse admin template: %w", err)
	}
	providers := make(map[string]struct{}, len(oauthProviderIDs))
	for _, id := range oauthProviderIDs {
		providers[id] = struct{}{}
	}
	if credentials == nil {
		credentials = staticCredentialStatus(nil)
	}
	return &manageableAdminHandler{snapshot: snapshot, catalog: catalog, credentials: credentials, tokens: tokens, oauthProviders: providers, template: tmpl}, nil
}

func (h *manageableAdminHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && (r.URL.Path == "/admin" || r.URL.Path == "/admin/"):
		h.render(w, r)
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
	default:
		http.NotFound(w, r)
	}
}

func (h *manageableAdminHandler) render(w http.ResponseWriter, r *http.Request) {
	data, err := h.view(r.Context())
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
		writeMutationError(w, http.StatusInternalServerError, "disconnect failed")
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) createProvider(w http.ResponseWriter, r *http.Request) {
	if h.catalog == nil {
		writeMutationError(w, http.StatusConflict, "catalog editing requires SQLite persistence")
		return
	}
	item, err := providerFromForm(r, r.FormValue("provider_id"))
	if err != nil {
		writeMutationError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.catalog.CreateProvider(r.Context(), item); err != nil {
		writeMutationError(w, http.StatusBadRequest, err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) updateProvider(w http.ResponseWriter, r *http.Request) {
	if h.catalog == nil {
		writeMutationError(w, http.StatusConflict, "catalog editing requires SQLite persistence")
		return
	}
	providerID := strings.TrimSpace(r.FormValue("provider_id"))
	item, err := providerFromForm(r, providerID)
	if err != nil {
		writeMutationError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.catalog.UpdateProvider(r.Context(), providerID, item); err != nil {
		writeMutationError(w, http.StatusBadRequest, err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) deleteProvider(w http.ResponseWriter, r *http.Request) {
	if h.catalog == nil {
		writeMutationError(w, http.StatusConflict, "catalog editing requires SQLite persistence")
		return
	}
	providerID := strings.TrimSpace(r.FormValue("provider_id"))
	if err := h.catalog.DeleteProvider(r.Context(), providerID); err != nil {
		writeMutationError(w, http.StatusBadRequest, err.Error())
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
		writeMutationError(w, http.StatusConflict, "catalog editing requires SQLite persistence")
		return
	}
	enabled, err := strconv.ParseBool(r.FormValue("enabled"))
	if err != nil {
		writeMutationError(w, http.StatusBadRequest, "invalid enabled value")
		return
	}
	if err := h.catalog.SetProviderEnabled(r.Context(), r.FormValue("provider_id"), enabled); err != nil {
		writeMutationError(w, http.StatusBadRequest, err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) setAPIKey(w http.ResponseWriter, r *http.Request) {
	if h.credentials == nil || !h.credentials.Editable() {
		writeMutationError(w, http.StatusConflict, "credential editing requires encrypted SQLite credentials")
		return
	}
	if err := h.credentials.SetAPIKey(r.Context(), r.FormValue("provider_id"), r.FormValue("api_key")); err != nil {
		writeMutationError(w, http.StatusBadRequest, err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) deleteAPIKey(w http.ResponseWriter, r *http.Request) {
	if h.credentials == nil || !h.credentials.Editable() {
		writeMutationError(w, http.StatusConflict, "credential editing requires encrypted SQLite credentials")
		return
	}
	if err := h.credentials.DeleteAPIKey(r.Context(), r.FormValue("provider_id")); err != nil {
		writeMutationError(w, http.StatusBadRequest, err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) setDefault(w http.ResponseWriter, r *http.Request) {
	if h.catalog == nil {
		writeMutationError(w, http.StatusConflict, "catalog editing requires SQLite persistence")
		return
	}
	protocolName := provider.Protocol(strings.TrimSpace(r.FormValue("protocol")))
	switch protocolName {
	case provider.ProtocolOpenAI, provider.ProtocolAnthropic, provider.ProtocolGemini:
	default:
		writeMutationError(w, http.StatusBadRequest, "invalid protocol")
		return
	}
	if err := h.catalog.SetDefault(r.Context(), protocolName, r.FormValue("provider_id")); err != nil {
		writeMutationError(w, http.StatusBadRequest, err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) setRoute(w http.ResponseWriter, r *http.Request) {
	if h.catalog == nil {
		writeMutationError(w, http.StatusConflict, "catalog editing requires SQLite persistence")
		return
	}
	targets, err := parseRouteTargets(r.FormValue("targets"))
	if err != nil {
		writeMutationError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.catalog.SetRoute(r.Context(), r.FormValue("model"), targets); err != nil {
		writeMutationError(w, http.StatusBadRequest, err.Error())
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) deleteRoute(w http.ResponseWriter, r *http.Request) {
	if h.catalog == nil {
		writeMutationError(w, http.StatusConflict, "catalog editing requires SQLite persistence")
		return
	}
	if err := h.catalog.DeleteRoute(r.Context(), r.FormValue("model")); err != nil {
		writeMutationError(w, http.StatusBadRequest, err.Error())
		return
	}
	mutationOK(w)
}

func mutationOK(w http.ResponseWriter) {
	w.Header().Set("HX-Refresh", "true")
	w.WriteHeader(http.StatusNoContent)
}

var mutationErrorTemplate = template.Must(template.New("admin-mutation-error").Parse(`<div class="alert rounded-lg border border-red-900 bg-red-950 p-2.5 text-red-300" role="alert">{{.Message}}</div>`))

func writeMutationError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = mutationErrorTemplate.Execute(w, struct{ Message string }{Message: message})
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

func (h *manageableAdminHandler) view(ctx context.Context) (pageData, error) {
	snapshot := h.snapshot
	if h.catalog != nil {
		loaded, err := h.catalog.Load(ctx)
		if err != nil {
			return pageData{}, err
		}
		snapshot = loaded
	}
	data := pageData{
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
	return data, nil
}

const adminTemplate = `<!doctype html>
<html lang="en" class="dark"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>kokekokkor admin</title>
<script src="https://cdn.jsdelivr.net/npm/@tailwindcss/browser@4.1.18"></script>
<script src="https://cdn.jsdelivr.net/npm/htmx.org@4.0.2/dist/htmx.min.js" integrity="sha384-6NzMyCdh08UZ4b4M17SJJKQLdDijx4z2IqqKLKD0Q/PzCFQLpFuk3konY0WgqbTy" crossorigin="anonymous"></script>
<style>:root{color-scheme:dark}body{font-family:ui-sans-serif,system-ui,sans-serif}a{color:#9bc6ff}button,input,select{font:inherit;background:#111;border:1px solid #555;border-radius:8px;padding:7px 10px;color:#eee}code{word-break:break-all}.dot{width:8px;height:8px;border-radius:50%;background:#555;flex:none}.dot.ok{background:#8ee6a1}.dot.warn{background:#e6c25e}.ok{color:#8ee6a1}.off{color:#aaa}.alerts:empty{display:none}.htmx-indicator{display:none}.htmx-request.htmx-indicator,.htmx-request .htmx-indicator{display:inline-flex}.spinner{width:12px;height:12px;border:2px solid #444;border-top-color:#9bc6ff;border-radius:50%;animation:admin-spin .6s linear infinite}@keyframes admin-spin{to{transform:rotate(360deg)}}</style></head>
<body class="bg-neutral-950 text-neutral-100 antialiased"><div class="layout flex min-h-screen flex-col md:flex-row"><nav class="sidebar flex w-full flex-none flex-col gap-4 overflow-y-auto border-b border-neutral-800 bg-neutral-900/60 p-4 md:sticky md:top-0 md:h-screen md:w-64 md:border-b-0 md:border-r" aria-label="Admin sections"><div class="brand text-lg font-bold">kokekokkor<small class="mt-1 block text-xs font-normal text-neutral-400">Gateway administration</small></div><div class="snav flex flex-row flex-wrap gap-1 md:flex-col" role="list"><a class="flex items-center gap-2.5 rounded-lg border border-transparent px-2.5 py-2 text-neutral-200 hover:border-neutral-700 hover:bg-neutral-800" role="listitem" href="#providers"><span class="dot h-2 w-2 flex-none rounded-full {{if .Providers}}ok{{end}}"></span><span>Providers · ผู้ให้บริการ<span class="th block text-xs text-neutral-400">{{.ProviderEnabled}}/{{.ProviderTotal}} enabled</span></span><span class="meta ml-auto text-xs text-sky-300">{{.ProviderTotal}}</span></a><a class="flex items-center gap-2.5 rounded-lg border border-transparent px-2.5 py-2 text-neutral-200 hover:border-neutral-700 hover:bg-neutral-800" role="listitem" href="#defaults"><span class="dot h-2 w-2 flex-none rounded-full {{if eq .DefaultSet .DefaultTotal}}ok{{else}}warn{{end}}"></span><span>Defaults · ค่าเริ่มต้น<span class="th block text-xs text-neutral-400">{{.DefaultSet}}/{{.DefaultTotal}} set</span></span><span class="meta ml-auto text-xs text-sky-300">{{.DefaultSet}}/{{.DefaultTotal}}</span></a><a class="flex items-center gap-2.5 rounded-lg border border-transparent px-2.5 py-2 text-neutral-200 hover:border-neutral-700 hover:bg-neutral-800" role="listitem" href="#routes"><span class="dot h-2 w-2 flex-none rounded-full {{if .Routes}}ok{{end}}"></span><span>Routes · เส้นทาง<span class="th block text-xs text-neutral-400">{{.RouteTotal}} configured</span></span><span class="meta ml-auto text-xs text-sky-300">{{.RouteTotal}}</span></a><a class="flex items-center gap-2.5 rounded-lg border border-transparent px-2.5 py-2 text-neutral-200 hover:border-neutral-700 hover:bg-neutral-800" role="listitem" href="#keys"><span class="dot h-2 w-2 flex-none rounded-full {{if .KeyConfigured}}ok{{end}}"></span><span>API keys · คีย์<span class="th block text-xs text-neutral-400">{{.KeyConfigured}} configured · never rendered</span></span><span class="meta ml-auto text-xs text-sky-300">{{.KeyConfigured}}</span></a><a class="flex items-center gap-2.5 rounded-lg border border-transparent px-2.5 py-2 text-neutral-200 hover:border-neutral-700 hover:bg-neutral-800" role="listitem" href="#oauth"><span class="dot h-2 w-2 flex-none rounded-full {{if .OAuthConnected}}ok{{end}}"></span><span>OAuth · เชื่อมต่อ<span class="th block text-xs text-neutral-400">{{.OAuthConnected}} connected</span></span><span class="meta ml-auto text-xs text-sky-300">{{.OAuthConnected}}</span></a></div><div class="sfoot mt-auto hidden text-xs text-neutral-500 md:block">HTMX v4 · Tailwind v4 · secrets are never rendered</div></nav><main class="main mx-auto w-full min-w-0 max-w-5xl flex-1 px-4 py-5 md:px-7 md:py-8"><header class="flex items-start justify-between gap-5"><div><h1 class="mb-2 text-2xl font-bold">kokekokkor</h1><div class="muted text-neutral-400">Gateway administration · secrets are never rendered</div></div><form method="post" action="/admin/logout"><input type="hidden" name="csrf_token" value="{{.CSRF}}"><button type="submit" class="rounded-lg border border-neutral-700 px-3 py-1.5 text-neutral-200 hover:bg-neutral-800">Sign out</button></form></header><div id="admin-alerts" class="alerts mb-4" aria-live="polite"></div>
<h2 class="mb-3 mt-8 scroll-mt-4 text-xl font-semibold" id="providers">Providers</h2><div id="keys"></div><div id="oauth"></div><div class="grid grid gap-3 sm:grid-cols-2 xl:grid-cols-3">{{range .Providers}}<section class="card rounded-xl border border-neutral-800 bg-neutral-900 p-4"><div class="row my-1.5 flex items-center justify-between gap-4"><strong>{{.ID}}</strong><span class="tag rounded-full border border-neutral-700 px-2 py-0.5 text-xs text-neutral-300">{{.Protocol}}</span></div><div class="row my-1.5 flex items-center justify-between gap-4"><span>Status</span><span class="{{if .Enabled}}ok text-emerald-300{{else}}off text-neutral-400{{end}}">{{if .Enabled}}enabled{{else}}disabled{{end}}</span></div><div class="row my-1.5 flex items-center justify-between gap-4"><span>API key</span><span>{{if .APIKey}}configured{{else}}not configured{{end}}</span></div><div class="row my-1.5 flex items-center justify-between gap-4"><span>OAuth</span><span>{{if .OAuthConnected}}connected{{else if .OAuthAvailable}}not connected{{else}}unavailable{{end}}</span></div><div><code class="break-all text-xs text-neutral-300">{{.BaseURL}}</code></div>{{if $.Editable}}<form class="stack mt-3 grid gap-2" hx-post="/admin/providers/update" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="provider_id" value="{{.ID}}"><input name="protocol" value="{{.Protocol}}" aria-label="protocol" required><input name="base_url" value="{{.BaseURL}}" aria-label="base URL" required><select name="enabled" aria-label="enabled"><option value="true" {{if .Enabled}}selected{{end}}>enabled</option><option value="false" {{if not .Enabled}}selected{{end}}>disabled</option></select><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button type="submit" class="rounded-lg bg-sky-600 px-3 py-1.5 font-medium text-white hover:bg-sky-500">Save provider</button></form><form class="mt-2" hx-post="/admin/providers/delete" hx-confirm="Delete provider {{.ID}}? Defaults and routes must be cleared first." hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="provider_id" value="{{.ID}}"><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button class="danger rounded-lg border border-red-900 bg-red-950 px-3 py-1.5 text-red-300 hover:bg-red-900">Delete provider</button></form>{{end}}{{if $.CredentialEditable}}<form class="inline mt-2.5 flex flex-wrap items-center gap-2" hx-post="/admin/credentials/api-key" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="provider_id" value="{{.ID}}"><input class="grow min-w-[180px] flex-1" type="password" name="api_key" placeholder="replace API key" autocomplete="new-password" required><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button type="submit" class="rounded-lg bg-sky-600 px-3 py-1.5 font-medium text-white hover:bg-sky-500">Save key</button></form>{{if .APIKey}}<form class="mt-2" hx-post="/admin/credentials/api-key/delete" hx-confirm="Remove API key for {{.ID}}?" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="provider_id" value="{{.ID}}"><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button class="danger rounded-lg border border-red-900 bg-red-950 px-3 py-1.5 text-red-300 hover:bg-red-900">Remove API key</button></form>{{end}}{{end}}{{if .OAuthAvailable}}<div class="mt-2.5">{{if .OAuthConnected}}<form hx-delete="/admin/oauth/{{.ID}}" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button class="danger rounded-lg border border-red-900 bg-red-950 px-3 py-1.5 text-red-300 hover:bg-red-900" hx-confirm="Disconnect OAuth for {{.ID}}?">Disconnect OAuth</button></form>{{else}}<a href="/oauth/{{.ID}}/start">Connect OAuth</a>{{end}}</div>{{end}}</section>{{end}}</div>
{{if .Editable}}<h3 class="mb-2 mt-6 text-lg font-semibold">Add provider</h3><form class="inline flex flex-wrap items-center gap-2" hx-post="/admin/providers" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{.CSRF}}"><input name="provider_id" placeholder="provider id" required><input name="protocol" placeholder="openai | anthropic | gemini" required><input class="grow min-w-[180px] flex-1" name="base_url" placeholder="https://usecase.example" required><select name="enabled"><option value="true" selected>enabled</option><option value="false">disabled</option></select><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button type="submit" class="rounded-lg bg-sky-600 px-3 py-1.5 font-medium text-white hover:bg-sky-500">Add provider</button></form>{{end}}
<h2 class="mb-3 mt-8 scroll-mt-4 text-xl font-semibold" id="defaults">Protocol defaults</h2><div class="grid grid gap-3 sm:grid-cols-2 xl:grid-cols-3">{{range .Defaults}}<div class="card rounded-xl border border-neutral-800 bg-neutral-900 p-4"><div class="row my-1.5 flex items-center justify-between gap-4"><span>{{.Protocol}}</span><strong>{{if .ProviderID}}{{.ProviderID}}{{else}}none{{end}}</strong></div>{{if $.Editable}}<form class="inline flex flex-wrap items-center gap-2" hx-post="/admin/defaults" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="protocol" value="{{.Protocol}}"><input class="grow min-w-[180px] flex-1" name="provider_id" value="{{.ProviderID}}" placeholder="provider id (blank clears)"><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button type="submit" class="rounded-lg bg-sky-600 px-3 py-1.5 font-medium text-white hover:bg-sky-500">Apply</button></form>{{end}}</div>{{end}}</div>
<h2 class="mb-3 mt-8 scroll-mt-4 text-xl font-semibold" id="routes">Model routes</h2>{{range .Routes}}<div class="route my-2 rounded-r-lg border-l-2 border-neutral-600 bg-neutral-900/50 p-3"><strong>{{.Model}}</strong><ul class="my-2 list-disc pl-5">{{range .Targets}}<li>{{.}}</li>{{end}}</ul>{{if $.Editable}}<form class="inline flex flex-wrap items-center gap-2" hx-post="/admin/routes" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="model" value="{{.Model}}"><input class="grow min-w-[180px] flex-1" name="targets" value="{{.TargetSpec}}" aria-label="route targets"><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button type="submit" class="rounded-lg bg-sky-600 px-3 py-1.5 font-medium text-white hover:bg-sky-500">Apply</button></form><form class="mt-2" hx-post="/admin/routes/delete" hx-confirm="Delete route {{.Model}}?" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="model" value="{{.Model}}"><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button class="danger rounded-lg border border-red-900 bg-red-950 px-3 py-1.5 text-red-300 hover:bg-red-900">Delete</button></form>{{end}}</div>{{else}}<div class="muted text-neutral-400">No model-specific routes configured.</div>{{end}}
{{if .Editable}}<h3 class="mb-2 mt-6 text-lg font-semibold">Add route</h3><form class="inline flex flex-wrap items-center gap-2" hx-post="/admin/routes" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{.CSRF}}"><input name="model" placeholder="model" required><input class="grow min-w-[180px] flex-1" name="targets" placeholder="provider[:upstream-model], ..." required><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button type="submit" class="rounded-lg bg-sky-600 px-3 py-1.5 font-medium text-white hover:bg-sky-500">Add route</button></form>{{else}}<p class="muted text-neutral-400">Catalog editing requires SQLite persistence.</p>{{end}}</main></div></body></html>`

// ---- from admin_session.go ----
const adminSessionCookie = "kokekokkor_admin_session"
const maxAdminFormBodyBytes = 1 << 20
const maxAdminSessions = 64
const adminContentSecurityPolicy = "default-src 'none'; script-src https://cdn.jsdelivr.net; style-src 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'; object-src 'none'"

type sessionContextKey struct{}

type adminSession struct {
	CSRF      string
	ExpiresAt time.Time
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
}

const adminSessionSweepInterval = 16

func NewSessionAuth(password string, ttl time.Duration, next http.Handler) *SessionAuth {
	return &SessionAuth{
		password: password,
		ttl:      ttl,
		next:     next,
		now:      time.Now,
		sessions: make(map[string]adminSession),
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
			w.WriteHeader(http.StatusMethodNotAllowed)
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
			w.WriteHeader(http.StatusMethodNotAllowed)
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
	password := r.Form.Get("password")
	if !secretEqual(password, a.password) {
		a.renderLogin(w, http.StatusUnauthorized, "invalid password")
		return
	}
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
	now := a.now().UTC()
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

var loginTemplate = template.Must(template.New("admin-login").Parse(`<!doctype html><html lang="en" class="dark"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>kokekokkor admin login</title><script src="https://cdn.jsdelivr.net/npm/@tailwindcss/browser@4.1.18"></script><style>:root{color-scheme:dark}body{font-family:ui-sans-serif,system-ui,sans-serif}.error{color:#fca5a5}</style></head><body class="bg-neutral-950 text-neutral-100 antialiased"><div class="mx-auto max-w-md px-6 py-[12vh]"><h1 class="text-2xl font-bold">kokekokkor</h1><p class="mb-4 mt-1 text-neutral-400">Gateway administration</p><form method="post" action="/admin/login" class="grid gap-3.5 rounded-xl border border-neutral-800 bg-neutral-900 p-5"><label class="grid gap-2 text-sm">Password <input type="password" name="password" autocomplete="current-password" required autofocus class="rounded-lg border border-neutral-700 bg-neutral-950 px-3 py-2.5 text-neutral-100"></label>{{if .Message}}<div class="error rounded-lg border border-red-900 bg-red-950 px-3 py-2 text-sm" role="alert">{{.Message}}</div>{{end}}<button type="submit" class="rounded-lg bg-sky-600 px-3 py-2.5 font-medium text-white hover:bg-sky-500">Sign in</button></form></div></body></html>`))

// ---- from auth.go ----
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

// ---- from fiber.go ----
// Package fiberhttp is the gated Fiber v3 edge adapter. The stdlib mux in
// internal/handler remains the default engine; Fiber only fronts it via the
// official adaptor until the Hijacker/Flusher path (pure-Go websocket + SSE
// streams) is proven behind KOKEKOKKOR_HTTP_ENGINE=fiber.
type Engine struct {
	app     *fiber.App
	handler http.Handler
}

func NewEngine(handler http.Handler) *Engine {
	app := fiber.New()
	app.Use(adaptor.HTTPHandler(handler))
	return &Engine{app: app, handler: handler}
}

func (e *Engine) App() *fiber.App { return e.app }

func (e *Engine) Handler() http.Handler { return e.handler }

// ---- from log.go ----
// Logger exposes structured logging to the flat handler layer.
type Logger interface {
	Slog() *slog.Logger
}

// ---- from oauth_exchanger.go ----
const (
	defaultTokenRequestTimeout = 15 * time.Second
	maxOAuthErrorBodyBytes     = 16 << 10
	maxOAuthTokenBodyBytes     = 1 << 20
)

type Exchanger struct {
	client *http.Client
	now    func() time.Time
}

// ExchangeRequest is the wire-level authorization-code exchange payload.
type ExchangeRequest struct {
	Code         string
	CodeVerifier string
	RedirectURI  string
}

func NewExchanger(client *http.Client) *Exchanger {
	if client == nil {
		client = &http.Client{Timeout: defaultTokenRequestTimeout}
	}
	return &Exchanger{client: client, now: time.Now}
}

func (e *Exchanger) Exchange(ctx context.Context, provider domainoauth.Provider, request ExchangeRequest) (domainoauth.TokenSet, error) {
	return e.exchangeForm(ctx, provider.TokenURL, url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {provider.ClientID},
		"code":          {request.Code},
		"code_verifier": {request.CodeVerifier},
		"redirect_uri":  {request.RedirectURI},
	})
}

func (e *Exchanger) Refresh(ctx context.Context, provider domainoauth.Provider, current domainoauth.TokenSet) (domainoauth.TokenSet, error) {
	if strings.TrimSpace(current.RefreshToken) == "" {
		return domainoauth.TokenSet{}, fmt.Errorf("OAuth refresh token must not be empty")
	}
	return e.exchangeForm(ctx, provider.TokenURL, url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {provider.ClientID},
		"refresh_token": {current.RefreshToken},
	})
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

// ---- from oauth_handler.go ----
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
	http.Redirect(w, r, authorization.URL, http.StatusFound)
}

func (h *oauthCallbackHandler) callback(w http.ResponseWriter, r *http.Request, providerID string, provider domainoauth.Provider) {
	if r.URL.Query().Get("error") != "" {
		writeError(w, http.StatusBadRequest, "OAuth provider rejected the authorization request")
		return
	}
	_, err := h.service.Complete(r.Context(), provider, r.URL.Query().Get("state"), r.URL.Query().Get("code"), h.callbackURL(providerID))
	if err != nil {
		h.logFailure(r, providerID, "callback", err)
		writeError(w, http.StatusBadRequest, "OAuth authorization could not be completed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "connected", "provider": providerID})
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
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func loopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// ---- from oauth_profile.go ----
const (
	GoogleAuthorizationURL = "https://accounts.google.com/o/oauth2/v2/auth"
	GoogleTokenURL         = "https://oauth2.googleapis.com/token"
)

type ProfileOptions struct {
	ProviderID          string
	ClientID            string
	Scopes              []string
	AuthorizationURL    string
	TokenURL            string
	AuthorizationParams map[string]string
}

func GenericProfile(options ProfileOptions) (domainoauth.Provider, error) {
	provider := domainoauth.Provider{
		ID:                  strings.TrimSpace(options.ProviderID),
		ClientID:            strings.TrimSpace(options.ClientID),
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

func GeminiProfile(options ProfileOptions) (domainoauth.Provider, error) {
	defaults := ProfileOptions{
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

// ---- from server.go ----
const maxRequestHeaderBytes = 64 << 10

type Server struct {
	HTTP *http.Server
}

func NewWithAdmin(addr, gatewayAPIKey string, ready func() bool, openAI, anthropic, gemini, oauth, admin http.Handler, logger *slog.Logger) *Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health/live", func(w http.ResponseWriter, _ *http.Request) {
		writeServerHealth(w, http.StatusOK, "ok")
	})
	mux.HandleFunc("GET /health/ready", func(w http.ResponseWriter, _ *http.Request) {
		if !ready() {
			writeServerHealth(w, http.StatusServiceUnavailable, "not_ready")
			return
		}
		writeServerHealth(w, http.StatusOK, "ready")
	})

	if oauth != nil {
		mux.Handle("GET /oauth/{provider}/callback", oauth)
		if admin != nil {
			mux.HandleFunc("GET /oauth/{provider}/start", func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/admin/oauth/"+url.PathEscape(r.PathValue("provider"))+"/start", http.StatusSeeOther)
			})
		}
	}
	if admin != nil {
		mux.Handle("/admin", admin)
		mux.Handle("/admin/", admin)
		mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/admin", http.StatusSeeOther)
		})
	}
	mux.Handle("POST /v1/messages", anthropicAPIKeyAuth(gatewayAPIKey, anthropic))
	mux.Handle("POST /v1/messages/count_tokens", anthropicAPIKeyAuth(gatewayAPIKey, anthropic))
	mux.Handle("/v1beta/", geminiAPIKeyAuth(gatewayAPIKey, gemini))
	mux.Handle("/v1beta", geminiAPIKeyAuth(gatewayAPIKey, gemini))
	mux.Handle("/v1/", bearerAuth(gatewayAPIKey, openAI))
	mux.Handle("/v1", bearerAuth(gatewayAPIKey, openAI))

	handler := requestID(logging(logger, mux))
	return &Server{HTTP: &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    maxRequestHeaderBytes,
	}}
}

type accessLogResponseWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *accessLogResponseWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *accessLogResponseWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(data)
	w.bytes += int64(n)
	return n, err
}

func (w *accessLogResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *accessLogResponseWriter) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *accessLogResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("response writer does not support hijacking")
	}
	return hijacker.Hijack()
}

func (w *accessLogResponseWriter) Push(target string, opts *http.PushOptions) error {
	pusher, ok := w.ResponseWriter.(http.Pusher)
	if !ok {
		return http.ErrNotSupported
	}
	return pusher.Push(target, opts)
}

func logging(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		tracked := &accessLogResponseWriter{ResponseWriter: w}
		next.ServeHTTP(tracked, r)
		status := tracked.status
		if status == 0 {
			status = http.StatusOK
		}
		logger.Info("http request",
			"request_id", r.Header.Get("X-Request-ID"),
			"method", r.Method,
			"path", r.URL.Path,
			"status", status,
			"bytes", tracked.bytes,
			"duration", time.Since(started),
		)
	})
}

func writeServerHealth(w http.ResponseWriter, status int, state string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": state})
}

// ---- from server_middleware.go ----
func bearerAuth(expected string, next http.Handler) http.Handler {
	return middleware.BearerAuth(expected, next)
}

func anthropicAPIKeyAuth(expected string, next http.Handler) http.Handler {
	return middleware.AnthropicKeyAuth(expected, next)
}

func geminiAPIKeyAuth(expected string, next http.Handler) http.Handler {
	return middleware.GeminiKeyAuth(expected, next)
}

func requestID(next http.Handler) http.Handler {
	return middleware.RequestID(next)
}
