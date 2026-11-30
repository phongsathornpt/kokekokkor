package handler

// admin.handler.go — Admin/OAuth/server/auth edge surfaces.
import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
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

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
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

var mutationErrorTemplate = template.Must(template.New("admin-mutation-error").Parse(`<div class="alert rounded-lg border border-red-900 bg-red-950 p-2.5 text-red-300" role="alert" data-error-code="{{.Code}}">{{.Message}}</div>`))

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
<html lang="en" class="dark scroll-smooth"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>kokekokkor admin</title>
<script src="https://cdn.jsdelivr.net/npm/@tailwindcss/browser@4.1.18"></script>
<script src="https://cdn.jsdelivr.net/npm/htmx.org@4.0.2/dist/htmx.min.js" integrity="sha384-6NzMyCdh08UZ4b4M17SJJKQLdDijx4z2IqqKLKD0Q/PzCFQLpFuk3konY0WgqbTy" crossorigin="anonymous"></script>
<style>
:root{color-scheme:dark}
body{font-family:'Satoshi',ui-sans-serif,system-ui,-apple-system,sans-serif;background:#07080a}
.ambient-mesh{background-image:radial-gradient(ellipse 80% 50% at 50% -10%,rgba(56,189,248,.14),transparent 65%),radial-gradient(ellipse 60% 40% at 85% 20%,rgba(16,185,129,.08),transparent 60%)}
button,input,select{font:inherit;background:#0d0f13;border:1px solid #272b33;border-radius:10px;padding:8px 12px;color:#f3f4f6;transition:border-color .2s,background-color .2s,transform .2s}
input:focus,select:focus{outline:none;border-color:#38bdf8}
code{word-break:break-all}
.dot{width:8px;height:8px;border-radius:50%;background:#3f4451;flex:none}
.dot.ok{background:#34d399;box-shadow:0 0 10px rgba(52,211,153,.5)}
.dot.warn{background:#fbbf24;box-shadow:0 0 10px rgba(251,191,36,.4)}
.ok{color:#6ee7b7}.off{color:#9ca3af}
.alerts:empty{display:none}
.htmx-indicator{display:none}.htmx-request.htmx-indicator,.htmx-request .htmx-indicator{display:inline-flex}
.spinner{width:12px;height:12px;border:2px solid #333;border-top-color:#38bdf8;border-radius:50%;animation:admin-spin .6s linear infinite}
@keyframes admin-spin{to{transform:rotate(360deg)}}
@keyframes marquee-scroll{0%{transform:translateX(0)}100%{transform:translateX(-50%)}}
.marquee-track{display:flex;width:max-content;animation:marquee-scroll 28s linear infinite}
.marquee-wrap:hover .marquee-track{animation-play-state:paused}
</style></head>
<body class="ambient-mesh min-h-screen bg-[#07080a] text-neutral-100 antialiased selection:bg-sky-500/30 selection:text-sky-100">
<div class="sticky top-4 z-40 mx-auto max-w-6xl px-4">
<nav class="flex flex-wrap items-center justify-between gap-3 rounded-full border border-neutral-800/80 bg-neutral-900/75 px-4 py-2.5 shadow-2xl backdrop-blur-xl" aria-label="Admin sections">
<div class="flex items-center gap-3"><span class="dot ok"></span><span class="text-sm font-bold tracking-tight text-white">kokekokkor</span><span class="hidden text-xs text-neutral-400 sm:inline">Gateway administration</span></div>
<div class="flex flex-wrap items-center gap-1.5 text-xs font-medium">
<a class="rounded-full px-3 py-1.5 text-neutral-300 transition hover:bg-neutral-800 hover:text-white" href="#providers">Providers · {{.ProviderEnabled}}/{{.ProviderTotal}}</a>
<a class="rounded-full px-3 py-1.5 text-neutral-300 transition hover:bg-neutral-800 hover:text-white" href="#defaults">Defaults · {{.DefaultSet}}/{{.DefaultTotal}}</a>
<a class="rounded-full px-3 py-1.5 text-neutral-300 transition hover:bg-neutral-800 hover:text-white" href="#routes">Routes · {{.RouteTotal}}</a>
</div>
<form method="post" action="/admin/logout"><input type="hidden" name="csrf_token" value="{{.CSRF}}"><button type="submit" class="rounded-full border border-neutral-700/80 bg-neutral-950 px-3.5 py-1.5 text-xs font-semibold text-neutral-100 transition hover:border-neutral-500 hover:bg-neutral-800">Sign out</button></form>
</nav>
</div>

<main class="mx-auto w-full max-w-6xl overflow-x-hidden px-4 pb-24 pt-12 md:px-8">
<header class="mx-auto max-w-5xl py-10 text-center md:py-16">
<h1 class="mx-auto max-w-5xl text-[clamp(2.25rem,4.5vw,4rem)] font-bold leading-[1.08] tracking-tight text-white">Orchestrate <span class="inline-block h-9 w-20 rounded-full border border-sky-400/30 bg-gradient-to-r from-sky-500/30 via-emerald-400/25 to-indigo-500/30 align-middle mx-1.5"></span> model routing with zero secret exposure.</h1>
<p class="mx-auto mt-5 max-w-2xl text-base text-neutral-400">Gateway administration · secrets are never rendered · HTMX v4 live mutations</p>
<div class="mt-8 flex flex-wrap items-center justify-center gap-3">
<a href="#providers" class="rounded-full bg-neutral-100 px-6 py-2.5 text-sm font-semibold text-neutral-950 transition hover:bg-white">Manage Providers</a>
<a href="#routes" class="rounded-full border border-neutral-700 bg-neutral-900/80 px-6 py-2.5 text-sm font-semibold text-neutral-100 transition hover:border-neutral-500 hover:bg-neutral-800">Configure Routes</a>
</div>
</header>

<div id="admin-alerts" class="alerts mx-auto mb-8 max-w-4xl" aria-live="polite"></div>

<section class="py-6">
<div class="grid grid-flow-dense grid-cols-1 gap-4 md:grid-cols-4">
<div class="group relative overflow-hidden rounded-2xl border border-neutral-800/90 bg-neutral-900/60 p-6 transition hover:border-neutral-700 md:col-span-2">
<div class="flex items-center justify-between"><span class="text-xs font-medium uppercase tracking-wider text-neutral-400">Providers · ผู้ให้บริการ</span><span class="dot {{if .Providers}}ok{{end}}"></span></div>
<div class="mt-4 text-4xl font-bold tracking-tight text-white">{{.ProviderEnabled}}<span class="text-xl font-normal text-neutral-500"> / {{.ProviderTotal}}</span></div>
<p class="mt-2 text-xs text-neutral-400">API keys · {{.KeyConfigured}} configured · OAuth · {{.OAuthConnected}} connected</p>
</div>
<div class="group relative overflow-hidden rounded-2xl border border-neutral-800/90 bg-neutral-900/60 p-6 transition hover:border-neutral-700 md:col-span-1">
<div class="flex items-center justify-between"><span class="text-xs font-medium uppercase tracking-wider text-neutral-400">Defaults · ค่าเริ่มต้น</span><span class="dot {{if eq .DefaultSet .DefaultTotal}}ok{{else}}warn{{end}}"></span></div>
<div class="mt-4 text-4xl font-bold tracking-tight text-white">{{.DefaultSet}}<span class="text-xl font-normal text-neutral-500"> / {{.DefaultTotal}}</span></div>
<p class="mt-2 text-xs text-neutral-400">Protocol fallback targets</p>
</div>
<div class="group relative overflow-hidden rounded-2xl border border-neutral-800/90 bg-neutral-900/60 p-6 transition hover:border-neutral-700 md:col-span-1">
<div class="flex items-center justify-between"><span class="text-xs font-medium uppercase tracking-wider text-neutral-400">Routes · เส้นทาง</span><span class="dot {{if .Routes}}ok{{end}}"></span></div>
<div class="mt-4 text-4xl font-bold tracking-tight text-white">{{.RouteTotal}}</div>
<p class="mt-2 text-xs text-neutral-400">Explicit model aliases</p>
</div>
</div>
</section>

<div class="marquee-wrap my-8 overflow-hidden rounded-full border border-neutral-800/70 bg-neutral-900/40 py-2.5">
<div class="marquee-track gap-8 text-xs font-medium tracking-wide text-neutral-400">
<span class="px-4">TRANSPARENT FAST-PATH</span><span class="text-neutral-700">/</span>
<span class="px-4">AES-GCM-256 SEALED CREDENTIALS</span><span class="text-neutral-700">/</span>
<span class="px-4">LOCK-FREE ATOMIC ROUTING</span><span class="text-neutral-700">/</span>
<span class="px-4">STRICT CSRF &amp; HTTPONLY SESSIONS</span><span class="text-neutral-700">/</span>
<span class="px-4">TRANSPARENT FAST-PATH</span><span class="text-neutral-700">/</span>
<span class="px-4">AES-GCM-256 SEALED CREDENTIALS</span><span class="text-neutral-700">/</span>
<span class="px-4">LOCK-FREE ATOMIC ROUTING</span><span class="text-neutral-700">/</span>
<span class="px-4">STRICT CSRF &amp; HTTPONLY SESSIONS</span>
</div>
</div>

<section class="py-12 md:py-16">
<div class="mb-6 flex items-end justify-between gap-4"><div><h2 class="scroll-mt-24 text-2xl font-bold tracking-tight text-white" id="providers">Providers</h2><p class="mt-1 text-sm text-neutral-400">Upstream endpoints, sealed API keys, and OAuth connections.</p></div></div>
<div class="grid grid-flow-dense gap-4 sm:grid-cols-2 xl:grid-cols-3">{{range .Providers}}<section class="card group overflow-hidden rounded-2xl border border-neutral-800/90 bg-neutral-900/70 p-5 transition duration-300 hover:border-neutral-600">
<div class="flex items-center justify-between gap-3"><strong class="text-base font-semibold text-white">{{.ID}}</strong><span class="tag rounded-full border border-neutral-700 bg-neutral-950 px-2.5 py-0.5 text-xs font-medium text-neutral-300">{{.Protocol}}</span></div>
<div class="mt-4 grid gap-1.5 border-y border-neutral-800/80 py-3 text-xs">
<div class="flex items-center justify-between"><span class="text-neutral-400">Status</span><span class="{{if .Enabled}}ok font-medium text-emerald-300{{else}}off text-neutral-400{{end}}">{{if .Enabled}}enabled{{else}}disabled{{end}}</span></div>
<div class="flex items-center justify-between"><span class="text-neutral-400">API key</span><span class="text-neutral-200">{{if .APIKey}}configured{{else}}not configured{{end}}</span></div>
<div class="flex items-center justify-between"><span class="text-neutral-400">OAuth</span><span class="text-neutral-200">{{if .OAuthConnected}}connected{{else if .OAuthAvailable}}not connected{{else}}unavailable{{end}}</span></div>
</div>
<div class="mt-3"><code class="block truncate rounded-lg bg-neutral-950/80 px-2.5 py-1.5 text-xs text-neutral-300">{{.BaseURL}}</code></div>
{{if $.Editable}}<form class="stack mt-4 grid gap-2" hx-post="/admin/providers/update" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="provider_id" value="{{.ID}}"><input name="protocol" value="{{.Protocol}}" aria-label="protocol" required><input name="base_url" value="{{.BaseURL}}" aria-label="base URL" required><select name="enabled" aria-label="enabled"><option value="true" {{if .Enabled}}selected{{end}}>enabled</option><option value="false" {{if not .Enabled}}selected{{end}}>disabled</option></select><div class="mt-1 flex items-center gap-2"><button type="submit" class="flex-1 rounded-lg bg-sky-500 px-3 py-1.5 text-xs font-semibold text-neutral-950 transition hover:bg-sky-400">Save provider</button><span class="htmx-indicator spinner" role="status" aria-label="working"></span></div></form><form class="mt-2" hx-post="/admin/providers/delete" hx-confirm="Delete provider {{.ID}}? Defaults and routes must be cleared first." hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="provider_id" value="{{.ID}}"><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button class="danger w-full rounded-lg border border-red-900/80 bg-red-950/60 px-3 py-1.5 text-xs font-medium text-red-200 transition hover:bg-red-900">Delete provider</button></form>{{end}}
{{if $.CredentialEditable}}<form class="inline mt-3 flex flex-wrap items-center gap-2" hx-post="/admin/credentials/api-key" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="provider_id" value="{{.ID}}"><input class="min-w-[160px] flex-1 text-xs" type="password" name="api_key" placeholder="replace API key" autocomplete="new-password" required><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button type="submit" class="rounded-lg bg-neutral-100 px-3 py-1.5 text-xs font-semibold text-neutral-950 transition hover:bg-white">Save key</button></form>{{if .APIKey}}<form class="mt-2" hx-post="/admin/credentials/api-key/delete" hx-confirm="Remove API key for {{.ID}}?" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="provider_id" value="{{.ID}}"><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button class="danger w-full rounded-lg border border-red-900/80 bg-red-950/60 px-3 py-1.5 text-xs font-medium text-red-200 transition hover:bg-red-900">Remove API key</button></form>{{end}}{{end}}
{{if .OAuthAvailable}}<div class="mt-3">{{if .OAuthConnected}}<form hx-delete="/admin/oauth/{{.ID}}" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button class="danger w-full rounded-lg border border-red-900/80 bg-red-950/60 px-3 py-1.5 text-xs font-medium text-red-200 transition hover:bg-red-900" hx-confirm="Disconnect OAuth for {{.ID}}?">Disconnect OAuth</button></form>{{else}}<form method="post" action="/admin/oauth/{{.ID}}/start"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><button type="submit" class="w-full rounded-lg bg-sky-500 px-3 py-1.5 text-xs font-semibold text-neutral-950 transition hover:bg-sky-400">Connect OAuth</button></form>{{end}}</div>{{end}}
</section>{{end}}</div>
{{if .Editable}}<div class="mt-6 rounded-2xl border border-neutral-800/80 bg-neutral-900/50 p-5"><h3 class="mb-3 text-sm font-semibold uppercase tracking-wider text-neutral-300">Add provider</h3><form class="flex flex-wrap items-center gap-2.5" hx-post="/admin/providers" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{.CSRF}}"><input name="provider_id" placeholder="provider id" required><input name="protocol" placeholder="openai | anthropic | gemini" required><input class="min-w-[200px] flex-1" name="base_url" placeholder="https://api.example.com" required><select name="enabled"><option value="true" selected>enabled</option><option value="false">disabled</option></select><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button type="submit" class="rounded-lg bg-sky-500 px-4 py-2 text-sm font-semibold text-neutral-950 transition hover:bg-sky-400">Add provider</button></form></div>{{end}}
</section>

<section class="py-12 md:py-16">
<div class="mb-6"><h2 class="scroll-mt-24 text-2xl font-bold tracking-tight text-white" id="defaults">Protocol defaults</h2><p class="mt-1 text-sm text-neutral-400">Fallback provider per protocol when no explicit model route matches.</p></div>
<div class="flex flex-col gap-3 md:flex-row">{{range .Defaults}}<div class="card flex-1 rounded-2xl border border-neutral-800/90 bg-neutral-900/70 p-5 transition-all duration-300 hover:flex-[1.35] hover:border-neutral-600"><div class="mb-3 flex items-center justify-between gap-4"><span class="text-xs font-semibold uppercase tracking-wider text-neutral-400">{{.Protocol}}</span><strong class="text-sm text-white">{{if .ProviderID}}{{.ProviderID}}{{else}}none{{end}}</strong></div>{{if $.Editable}}<form class="flex flex-wrap items-center gap-2" hx-post="/admin/defaults" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="protocol" value="{{.Protocol}}"><input class="min-w-[160px] flex-1 text-xs" name="provider_id" value="{{.ProviderID}}" placeholder="provider id (blank clears)"><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button type="submit" class="rounded-lg bg-sky-500 px-3 py-1.5 text-xs font-semibold text-neutral-950 transition hover:bg-sky-400">Apply</button></form>{{end}}</div>{{end}}</div>
</section>

<section class="py-12 md:py-16">
<div class="mb-6"><h2 class="scroll-mt-24 text-2xl font-bold tracking-tight text-white" id="routes">Model routes</h2><p class="mt-1 text-sm text-neutral-400">Ordered failover chains and cross-protocol model aliases.</p></div>
<div class="grid gap-3">{{range .Routes}}<div class="route rounded-2xl border border-neutral-800/90 bg-neutral-900/60 p-5 transition hover:border-neutral-700"><div class="flex flex-wrap items-center justify-between gap-2"><strong class="text-base font-semibold text-white">{{.Model}}</strong></div><ul class="my-3 flex flex-wrap gap-2">{{range .Targets}}<li class="rounded-full border border-neutral-700/80 bg-neutral-950 px-3 py-1 text-xs text-neutral-300">{{.}}</li>{{end}}</ul>{{if $.Editable}}<div class="mt-3 flex flex-wrap items-center gap-2"><form class="flex flex-1 flex-wrap items-center gap-2" hx-post="/admin/routes" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="model" value="{{.Model}}"><input class="min-w-[200px] flex-1 text-xs" name="targets" value="{{.TargetSpec}}" aria-label="route targets"><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button type="submit" class="rounded-lg bg-sky-500 px-3 py-1.5 text-xs font-semibold text-neutral-950 transition hover:bg-sky-400">Apply</button></form><form hx-post="/admin/routes/delete" hx-confirm="Delete route {{.Model}}?" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="model" value="{{.Model}}"><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button class="danger rounded-lg border border-red-900/80 bg-red-950/60 px-3 py-1.5 text-xs font-medium text-red-200 transition hover:bg-red-900">Delete</button></form></div>{{end}}</div>{{else}}<div class="rounded-2xl border border-dashed border-neutral-800 p-6 text-center text-sm text-neutral-400">No model-specific routes configured.</div>{{end}}</div>
{{if .Editable}}<div class="mt-6 rounded-2xl border border-neutral-800/80 bg-neutral-900/50 p-5"><h3 class="mb-3 text-sm font-semibold uppercase tracking-wider text-neutral-300">Add route</h3><form class="flex flex-wrap items-center gap-2.5" hx-post="/admin/routes" hx-target="#admin-alerts" hx-swap="innerHTML"><input type="hidden" name="csrf_token" value="{{.CSRF}}"><input name="model" placeholder="model" required><input class="min-w-[200px] flex-1" name="targets" placeholder="provider[:upstream-model], ..." required><span class="htmx-indicator spinner" role="status" aria-label="working"></span><button type="submit" class="rounded-lg bg-sky-500 px-4 py-2 text-sm font-semibold text-neutral-950 transition hover:bg-sky-400">Add route</button></form></div>{{else}}<p class="mt-4 text-sm text-neutral-400">Catalog editing requires SQLite persistence.</p>{{end}}
</section>

<footer class="mt-16 flex flex-wrap items-center justify-between gap-4 border-t border-neutral-800/80 pt-8 text-xs text-neutral-500">
<span>kokekokkor · transparent LLM gateway</span>
<span>HTMX v4 · Tailwind v4 · secrets are never rendered</span>
</footer>
</main></body></html>`

const adminSessionCookie = "kokekokkor_admin_session"
const maxAdminFormBodyBytes = 1 << 20
const maxAdminSessions = 64
const adminContentSecurityPolicy = "default-src 'none'; script-src https://cdn.jsdelivr.net; style-src 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'; object-src 'none'"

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

var loginTemplate = template.Must(template.New("admin-login").Parse(`<!doctype html><html lang="en" class="dark"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>kokekokkor admin login</title><script src="https://cdn.jsdelivr.net/npm/@tailwindcss/browser@4.1.18"></script><style>:root{color-scheme:dark}body{font-family:'Satoshi',ui-sans-serif,system-ui,-apple-system,sans-serif;background:#07080a}.ambient-mesh{background-image:radial-gradient(ellipse 75% 50% at 50% 0%,rgba(56,189,248,.14),transparent 65%)}.error{color:#fca5a5}</style></head><body class="ambient-mesh min-h-screen bg-[#07080a] text-neutral-100 antialiased"><div class="mx-auto max-w-md px-6 py-[14vh]"><div class="mb-6 text-center"><h1 class="text-3xl font-bold tracking-tight text-white">kokekokkor</h1><p class="mt-1.5 text-sm text-neutral-400">Gateway administration</p></div><form method="post" action="/admin/login" class="grid gap-4 rounded-2xl border border-neutral-800/90 bg-neutral-900/75 p-6 shadow-2xl backdrop-blur-xl"><label class="grid gap-2 text-xs font-medium uppercase tracking-wider text-neutral-400">Password <input type="password" name="password" autocomplete="current-password" required autofocus class="rounded-xl border border-neutral-700 bg-neutral-950 px-3.5 py-2.5 text-sm text-neutral-100 focus:border-sky-400 focus:outline-none"></label>{{if .Message}}<div class="error rounded-xl border border-red-900/80 bg-red-950/70 px-3.5 py-2.5 text-sm" role="alert">{{.Message}}</div>{{end}}<button type="submit" class="rounded-xl bg-sky-500 px-4 py-2.5 text-sm font-semibold text-neutral-950 transition hover:bg-sky-400">Sign in</button></form></div></body></html>`))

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
	client *http.Client
	now    func() time.Time
}

func NewExchanger(client *http.Client) *Exchanger {
	if client == nil {
		client = &http.Client{Timeout: defaultTokenRequestTimeout}
	}
	return &Exchanger{client: client, now: time.Now}
}

func (e *Exchanger) Exchange(ctx context.Context, provider domainoauth.Provider, request dto.ExchangeRequest) (domainoauth.TokenSet, error) {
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
