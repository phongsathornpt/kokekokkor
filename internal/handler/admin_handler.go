package handler

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strconv"
	"strings"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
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
