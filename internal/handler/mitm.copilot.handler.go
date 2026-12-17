package handler

// mitm.copilot.handler.go — GitHub Copilot MITM interceptor.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
)

func resolveCopilotGatewayPath(reqPath string) (gatewayPath string, isAnthropic bool) {
	switch {
	case strings.Contains(reqPath, "/v1/messages"):
		return "/v1/messages", true
	case strings.Contains(reqPath, "/responses"):
		return "/v1/responses", false
	default:
		return "/v1/chat/completions", false
	}
}

func serveCopilotIntercept(w http.ResponseWriter, r *http.Request, body []byte, mappedModel string, openAI, anthropic http.Handler) {
	rewritten, err := RewriteTopLevelModel(body, mappedModel)
	if err != nil {
		writeMITMError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	gatewayPath, isAnthropic := resolveCopilotGatewayPath(r.URL.Path)
	target := openAI
	if isAnthropic {
		target = anthropic
	}
	if target == nil {
		writeMITMError(w, http.StatusServiceUnavailable, "unavailable", "target protocol handler is not configured")
		return
	}

	outReq := r.Clone(r.Context())
	outReq.URL.Path = gatewayPath
	outReq.URL.RawPath = ""
	outReq.Body = newReadCloser(rewritten)
	outReq.ContentLength = int64(len(rewritten))
	outReq.Header.Set("Content-Type", "application/json")
	outReq.Header.Del("Authorization")
	outReq.Header.Del("Content-Length")
	target.ServeHTTP(w, outReq)
}

func newReadCloser(b []byte) *bytesReadCloser {
	return &bytesReadCloser{Reader: bytes.NewReader(b)}
}

type bytesReadCloser struct {
	*bytes.Reader
}

func (*bytesReadCloser) Close() error { return nil }

func writeMITMError(w http.ResponseWriter, status int, errType, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errType,
		},
	})
}
