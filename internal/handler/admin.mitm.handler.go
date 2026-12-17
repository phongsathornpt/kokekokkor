package handler

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

func (h *manageableAdminHandler) buildMITMData(ctx context.Context, snapshot domaincatalog.Snapshot, mitmStatus *domainmitm.Status) (model.MITMData, error) {
	data := model.MITMData{CSRF: AdminCSRFToken(ctx)}
	data.Routes = buildRouteOptions(buildRouteViews(snapshot))
	if h.mitm == nil || mitmStatus == nil {
		return data, nil
	}
	data.Configured = true
	st := *mitmStatus
	data.Running = st.Running
	data.CertExists = st.CertExists
	data.CertTrusted = st.CertTrusted
	data.IsAdmin = st.IsAdmin
	data.ListenAddr = st.ListenAddr
	allAliases, err := h.mitm.AllAliases(ctx)
	if err != nil {
		return model.MITMData{}, err
	}
	for _, info := range h.mitm.Tools() {
		aliasMap := allAliases[info.ID]
		keys := make([]string, 0, len(aliasMap))
		for k := range aliasMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		lines := make([]string, 0, len(keys))
		entries := make([]model.MITMAliasView, 0, len(keys))
		for _, k := range keys {
			lines = append(lines, k+"="+aliasMap[k])
			entries = append(entries, model.MITMAliasView{Alias: k, Target: aliasMap[k]})
		}
		data.Tools = append(data.Tools, model.MITMToolView{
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
	return data, nil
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
