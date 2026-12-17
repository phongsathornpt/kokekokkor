package handler

// mitm.antigravity.handler.go — Antigravity CloudCode MITM interceptor.
// Unwraps CloudCode's {"request": ...} envelope into standard Gemini
// GenerateContent calls against kokekokkor's GeminiHandler, then re-wraps
// JSON or SSE responses into {"response": ...}.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
)

func serveAntigravityIntercept(w http.ResponseWriter, r *http.Request, body []byte, mappedModel string, gemini http.Handler) {
	isStream := strings.Contains(r.URL.Path, ":streamGenerateContent")
	if gemini == nil {
		writeAntigravityMITMError(w, isStream, http.StatusServiceUnavailable, "Gemini handler is not configured")
		return
	}

	innerBody, err := unwrapAntigravityEnvelope(body)
	if err != nil {
		writeAntigravityMITMError(w, isStream, http.StatusBadRequest, err.Error())
		return
	}

	action := "generateContent"
	rawQuery := ""
	if isStream {
		action = "streamGenerateContent"
		rawQuery = "alt=sse"
	}

	outReq := r.Clone(r.Context())
	outReq.Method = http.MethodPost
	outReq.URL.Path = fmt.Sprintf("/v1beta/models/%s:%s", mappedModel, action)
	outReq.URL.RawPath = ""
	outReq.URL.RawQuery = rawQuery
	outReq.Body = newReadCloser(innerBody)
	outReq.ContentLength = int64(len(innerBody))
	outReq.Header.Set("Content-Type", "application/json")
	outReq.Header.Del("Authorization")
	outReq.Header.Del("X-Goog-Api-Key")
	outReq.Header.Del("Content-Length")

	if !isStream {
		rec := httptest.NewRecorder()
		gemini.ServeHTTP(rec, outReq)
		res := rec.Result()
		defer res.Body.Close()

		copyPassthroughHeaders(w.Header(), res.Header)
		w.Header().Del("Content-Length")
		w.WriteHeader(res.StatusCode)
		if res.StatusCode >= 200 && res.StatusCode < 300 {
			wrapped, err := wrapCloudCodeResponse(rec.Body.Bytes())
			if err == nil {
				_, _ = w.Write(wrapped)
				return
			}
		}
		_, _ = w.Write(rec.Body.Bytes())
		return
	}

	sw := &antigravitySSEWriter{
		dst:     w,
		flusher: nil,
	}
	if f, ok := w.(http.Flusher); ok {
		sw.flusher = f
	}
	gemini.ServeHTTP(sw, outReq)
	sw.flushRemaining()
}

func unwrapAntigravityEnvelope(body []byte) ([]byte, error) {
	var env map[string]json.RawMessage
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("decode antigravity request: %w", err)
	}
	innerRaw := body
	if reqRaw, ok := env["request"]; ok && len(bytes.TrimSpace(reqRaw)) > 0 {
		innerRaw = reqRaw
	}
	var reqObj map[string]any
	if err := json.Unmarshal(innerRaw, &reqObj); err != nil {
		return nil, fmt.Errorf("decode inner gemini request: %w", err)
	}
	if tools, ok := reqObj["tools"].([]any); ok {
		for _, toolAny := range tools {
			toolMap, ok := toolAny.(map[string]any)
			if !ok {
				continue
			}
			decls, ok := toolMap["functionDeclarations"].([]any)
			if !ok {
				continue
			}
			for _, declAny := range decls {
				declMap, ok := declAny.(map[string]any)
				if !ok {
					continue
				}
				if params, ok := declMap["parameters"].(map[string]any); ok {
					declMap["parameters"] = normalizeAntigravitySchema(params)
				}
			}
		}
	}
	return json.Marshal(reqObj)
}

func normalizeAntigravitySchema(schema map[string]any) map[string]any {
	out := make(map[string]any, len(schema))
	for k, v := range schema {
		if k == "enumDescriptions" {
			continue
		}
		switch k {
		case "type":
			if s, ok := v.(string); ok {
				out[k] = strings.ToLower(s)
				continue
			}
		case "properties":
			if props, ok := v.(map[string]any); ok {
				nextProps := make(map[string]any, len(props))
				for pk, pv := range props {
					if pm, ok := pv.(map[string]any); ok {
						nextProps[pk] = normalizeAntigravitySchema(pm)
					} else {
						nextProps[pk] = pv
					}
				}
				out[k] = nextProps
				continue
			}
		case "items":
			if itemMap, ok := v.(map[string]any); ok {
				out[k] = normalizeAntigravitySchema(itemMap)
				continue
			}
		}
		out[k] = v
	}
	return out
}

func wrapCloudCodeResponse(raw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if !json.Valid(trimmed) {
		return nil, fmt.Errorf("invalid json")
	}
	var probe struct {
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(trimmed, &probe); err == nil && len(bytes.TrimSpace(probe.Response)) > 0 {
		return trimmed, nil
	}
	return json.Marshal(map[string]json.RawMessage{"response": trimmed})
}

type antigravitySSEWriter struct {
	dst         http.ResponseWriter
	flusher     http.Flusher
	statusCode  int
	wroteHeader bool
	buf         bytes.Buffer
}

func (w *antigravitySSEWriter) Header() http.Header { return w.dst.Header() }

func (w *antigravitySSEWriter) WriteHeader(statusCode int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.statusCode = statusCode
	w.dst.Header().Del("Content-Length")
	w.dst.WriteHeader(statusCode)
}

func (w *antigravitySSEWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.statusCode >= 300 || !strings.Contains(w.dst.Header().Get("Content-Type"), "text/event-stream") {
		n, err := w.dst.Write(p)
		if w.flusher != nil {
			w.flusher.Flush()
		}
		return n, err
	}
	w.buf.Write(p)
	for {
		line, err := w.buf.ReadBytes('\n')
		if err != nil {
			// Incomplete line; put back and wait for more bytes.
			if len(line) > 0 {
				rest := w.buf.Bytes()
				var next bytes.Buffer
				next.Write(line)
				next.Write(rest)
				w.buf = next
			}
			break
		}
		w.emitLine(line)
	}
	return len(p), nil
}

func (w *antigravitySSEWriter) emitLine(line []byte) {
	trimmed := strings.TrimSpace(string(line))
	if strings.HasPrefix(trimmed, "data:") {
		data := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
		if data != "" && data != "[DONE]" && json.Valid([]byte(data)) {
			if wrapped, err := wrapCloudCodeResponse([]byte(data)); err == nil {
				_, _ = fmt.Fprintf(w.dst, "data: %s\n", wrapped)
				if w.flusher != nil {
					w.flusher.Flush()
				}
				return
			}
		}
	}
	_, _ = w.dst.Write(line)
	if w.flusher != nil {
		w.flusher.Flush()
	}
}

func (w *antigravitySSEWriter) flushRemaining() {
	if w.buf.Len() == 0 {
		return
	}
	scanner := bufio.NewScanner(&w.buf)
	for scanner.Scan() {
		w.emitLine(append(scanner.Bytes(), '\n'))
	}
}

func writeAntigravityMITMError(w http.ResponseWriter, isStream bool, status int, msg string) {
	if isStream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		payload, _ := json.Marshal(map[string]any{"error": map[string]any{"message": msg}})
		_, _ = fmt.Fprintf(w, "data: %s\r\n\r\n", payload)
		return
	}
	writeMITMError(w, status, "mitm_error", msg)
}
