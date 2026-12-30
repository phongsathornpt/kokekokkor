package handler

// mitm.server.handler.go — MITM TLS request router dispatching intercepted
// IDE/CLI requests into kokekokkor's protocol handlers and passing all other
// traffic through via loop-safe DNS.

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
)

// MITMAliasLookup resolves per-tool model alias mappings on each intercepted turn.
type MITMAliasLookup func(domainmitm.Tool) map[string]string

// MITMOptions configures a MITMHandler.
type MITMOptions struct {
	Logger      *slog.Logger
	OpenAI      http.Handler
	Anthropic   http.Handler
	Gemini      http.Handler
	Passthrough *MITMPassthrough
	Aliases     MITMAliasLookup
	DebugDump   bool
	DumpDir     string
}

// MITMHandler routes incoming HTTPS MITM requests to per-tool interceptors or
// real-upstream passthrough.
type MITMHandler struct {
	opts MITMOptions
}

// NewMITMHandler creates a MITMHandler with the given options.
func NewMITMHandler(opts MITMOptions) *MITMHandler {
	return &MITMHandler{opts: opts}
}

func (h *MITMHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_mitm_health" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "pid": os.Getpid()})
		return
	}

	isLocal := strings.EqualFold(r.Header.Get("X-Request-Source"), "local")
	tool, toolOK := domainmitm.ToolForHost(r.Host)
	isChat := toolOK && domainmitm.IsChatRequest(tool, r.URL.Path, r.Header)
	shouldDump := h.opts.DebugDump && h.opts.DumpDir != "" && !domainmitm.IsDumpBlacklisted(r.URL.RequestURI())

	// Fast-path passthrough: stream non-intercepted requests directly without
	// buffering up to MaxReplayBodyBytes (or inflating gzip) in RAM.
	if !shouldDump && (isLocal || !isChat) && tool != domainmitm.ToolAntigravity {
		h.passthrough(w, r, nil)
		return
	}

	body, err := ReplayBody(r)
	if err != nil {
		writeMITMError(w, http.StatusRequestEntityTooLarge, "mitm_error", err.Error())
		return
	}
	body, err = decodeMITMRequestBody(r, body)
	if err != nil {
		status := http.StatusBadRequest
		if err == ErrReplayBodyTooLarge {
			status = http.StatusRequestEntityTooLarge
		}
		writeMITMError(w, status, "mitm_error", err.Error())
		return
	}

	if shouldDump {
		h.dumpRequest(r, body)
	}

	if isLocal || !isChat {
		h.passthrough(w, r, body)
		return
	}

	if tool == domainmitm.ToolKiro && isBinaryEventStream(body) {
		h.passthrough(w, r, body)
		return
	}

	model := domainmitm.ExtractModel(r.URL.RequestURI(), body)
	if domainmitm.ShouldSkipMapping(tool, model) {
		h.passthrough(w, r, body)
		return
	}

	var aliases map[string]string
	if h.opts.Aliases != nil {
		aliases = h.opts.Aliases(tool)
	}
	mappedModel := domainmitm.ResolveAlias(tool, model, aliases)
	if mappedModel == "" {
		h.passthrough(w, r, body)
		return
	}

	switch tool {
	case domainmitm.ToolAntigravity:
		serveAntigravityIntercept(w, r, body, mappedModel, h.opts.Gemini)
	case domainmitm.ToolCopilot:
		serveCopilotIntercept(w, r, body, mappedModel, h.opts.OpenAI, h.opts.Anthropic)
	case domainmitm.ToolKiro:
		serveKiroIntercept(w, r, body, mappedModel, h.opts.OpenAI)
	default:
		h.passthrough(w, r, body)
	}
}

func (h *MITMHandler) passthrough(w http.ResponseWriter, r *http.Request, body []byte) {
	if h.opts.Passthrough == nil {
		writeMITMError(w, http.StatusBadGateway, "mitm_error", "passthrough is not configured")
		return
	}
	h.opts.Passthrough.ServeHTTP(w, r, body)
}

// decodeMITMRequestBody transparently inflates gzip-encoded requests. Antigravity
// Desktop compresses model API request bodies above a configurable threshold;
// decoders such as the Antigravity CloudCode wrapper require plain JSON. The
// Content-Encoding header is cleared so downstream handlers forward the decoded
// body without a stale compression marker.
func decodeMITMRequestBody(r *http.Request, body []byte) ([]byte, error) {
	encoding := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
	if encoding == "" || encoding == "identity" {
		return body, nil
	}
	if !strings.Contains(encoding, "gzip") {
		return body, nil
	}
	if len(body) == 0 {
		r.Header.Del("Content-Encoding")
		return body, nil
	}
	reader, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	inflated, err := io.ReadAll(io.LimitReader(reader, MaxReplayBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(inflated)) > MaxReplayBodyBytes {
		return nil, ErrReplayBodyTooLarge
	}
	r.Header.Del("Content-Encoding")
	r.Header.Del("Content-Length")
	r.ContentLength = int64(len(inflated))
	return inflated, nil
}

func (h *MITMHandler) dumpRequest(r *http.Request, body []byte) {
	if err := os.MkdirAll(h.opts.DumpDir, 0o755); err != nil {
		return
	}
	const maxDumpBytes = 256 * 1024
	if len(body) > maxDumpBytes {
		body = body[:maxDumpBytes]
	}
	name := time.Now().UTC().Format("20060102T150405.000Z") + "_req.json"
	payload := map[string]any{
		"method":  r.Method,
		"host":    r.Host,
		"url":     r.URL.RequestURI(),
		"headers": r.Header,
		"body":    string(body),
	}
	encoded, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(h.opts.DumpDir, name), encoded, 0o600)
}
