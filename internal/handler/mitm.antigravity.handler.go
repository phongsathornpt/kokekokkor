package handler

// mitm.antigravity.handler.go — Antigravity CloudCode MITM interceptor.
// Unwraps CloudCode's {"request": ...} envelope into standard Gemini
// GenerateContent calls against kokekokkor's GeminiHandler, then re-wraps
// JSON or SSE responses into {"response": ...}.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

const (
	maxMITMSSELineBytes     = 8 << 20
	maxMITMBufferedRespSize = 64 << 20
)

type boundedResponseRecorder struct {
	header     http.Header
	body       bytes.Buffer
	statusCode int
	overflow   bool
}

func newBoundedResponseRecorder() *boundedResponseRecorder {
	return &boundedResponseRecorder{header: make(http.Header)}
}

func (r *boundedResponseRecorder) Header() http.Header { return r.header }

func (r *boundedResponseRecorder) WriteHeader(code int) {
	if r.statusCode == 0 {
		r.statusCode = code
	}
}

func (r *boundedResponseRecorder) Write(p []byte) (int, error) {
	if r.statusCode == 0 {
		r.statusCode = http.StatusOK
	}
	if r.body.Len()+len(p) > maxMITMBufferedRespSize {
		r.overflow = true
		return 0, fmt.Errorf("MITM buffered response exceeds %d byte limit", maxMITMBufferedRespSize)
	}
	return r.body.Write(p)
}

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
	outReq.Header.Del("Content-Encoding")
	outReq.Header.Del("Authorization")
	outReq.Header.Del("X-Goog-Api-Key")
	outReq.Header.Del("Content-Length")

	if !isStream {
		rec := newBoundedResponseRecorder()
		gemini.ServeHTTP(rec, outReq)
		if rec.overflow {
			writeAntigravityMITMError(w, false, http.StatusBadGateway, "upstream response exceeds MITM buffer limit")
			return
		}
		statusCode := rec.statusCode
		if statusCode == 0 {
			statusCode = http.StatusOK
		}
		copyPassthroughHeaders(w.Header(), rec.header)
		w.Header().Del("Content-Length")
		w.WriteHeader(statusCode)
		if statusCode >= 200 && statusCode < 300 {
			wrapped, err := wrapCloudCodeResponse(rec.body.Bytes())
			if err == nil {
				_, _ = w.Write(wrapped)
				return
			}
		}
		_, _ = w.Write(rec.body.Bytes())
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
	return json.Marshal(sanitizeAntigravityInnerRequest(reqObj))
}

// sanitizeAntigravityInnerRequest converts a CloudCode request envelope's
// inner payload into the portable Gemini generateContent shape accepted by
// the gateway's strict Gemini codec.
//
// Antigravity Desktop adds CloudCode transport fields (sessionId,
// safetySettings, toolConfig mode VALIDATED, thought markers, ...) that are
// either transport-only or provider-specific. 9router normalizes these in its
// antigravityToOpenAIRequest/antigravity response translators; kokekokkor keeps
// the same behavior at the MITM boundary so the core canonical translators
// retain their strict unsupported-feature boundaries.
func sanitizeAntigravityInnerRequest(reqObj map[string]any) map[string]any {
	out := make(map[string]any, len(reqObj))
	if contents, ok := reqObj["contents"]; ok {
		out["contents"] = sanitizeAntigravityContents(contents)
	}
	if system, ok := reqObj["systemInstruction"]; ok {
		if text, isString := system.(string); isString {
			if strings.TrimSpace(text) != "" {
				out["systemInstruction"] = map[string]any{"parts": []any{map[string]any{"text": text}}}
			}
		} else if sanitized := sanitizeAntigravityContent(system); sanitized != nil {
			out["systemInstruction"] = sanitized
		}
	}
	if tools, ok := reqObj["tools"].([]any); ok {
		out["tools"] = sanitizeAntigravityTools(tools)
	}
	if toolConfig, ok := reqObj["toolConfig"].(map[string]any); ok {
		if sanitized := sanitizeAntigravityToolConfig(toolConfig); sanitized != nil {
			out["toolConfig"] = sanitized
		}
	}
	if genConfig, ok := reqObj["generationConfig"].(map[string]any); ok {
		if sanitized := sanitizeAntigravityGenerationConfig(genConfig); sanitized != nil {
			out["generationConfig"] = sanitized
		}
	}
	return out
}

func sanitizeAntigravityContents(raw any) []any {
	contents, ok := raw.([]any)
	if !ok {
		return []any{}
	}
	out := make([]any, 0, len(contents))
	pendingCallIDs := make(map[string][]string)
	for _, item := range contents {
		contentMap, ok := item.(map[string]any)
		if !ok {
			continue
		}
		sanitized := sanitizeAntigravityContent(contentMap)
		if sanitized == nil {
			continue
		}
		// Assign stable ids to function calls/responses that arrive without one
		// so the Gemini decoder can pair tool results without rejecting the turn.
		pendingCallIDs = assignAntigravityToolCallIDs(sanitized, pendingCallIDs)
		out = append(out, sanitized)
	}
	return out
}

func sanitizeAntigravityContent(raw any) map[string]any {
	contentMap, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]any, 2)
	if role, ok := contentMap["role"].(string); ok && role != "" {
		out["role"] = role
	}
	parts, ok := contentMap["parts"].([]any)
	if !ok {
		return nil
	}
	cleanParts := make([]any, 0, len(parts))
	for _, partAny := range parts {
		partMap, ok := partAny.(map[string]any)
		if !ok {
			continue
		}
		if thought, _ := partMap["thought"].(bool); thought {
			// Antigravity thought parts are provider-local reasoning traces. They
			// have no portable request representation in cross-protocol targets.
			if _, hasCall := partMap["functionCall"]; !hasCall {
				continue
			}
		}
		clean := sanitizeAntigravityPart(partMap)
		if clean == nil {
			continue
		}
		cleanParts = append(cleanParts, clean)
	}
	if len(cleanParts) == 0 {
		return nil
	}
	out["parts"] = cleanParts
	return out
}

var antigravityPartKeys = map[string]struct{}{
	"text":             {},
	"inlineData":       {},
	"fileData":         {},
	"functionCall":     {},
	"functionResponse": {},
	"thought":          {},
	"thoughtSignature": {},
}

func sanitizeAntigravityPart(part map[string]any) map[string]any {
	clean := make(map[string]any, len(part))
	for key, value := range part {
		if _, ok := antigravityPartKeys[key]; !ok {
			continue
		}
		switch key {
		case "inlineData":
			clean[key] = sanitizeAntigravityBlob(value, true)
		case "fileData":
			clean[key] = sanitizeAntigravityBlob(value, false)
		case "functionCall", "functionResponse":
			clean[key] = sanitizeAntigravityFunctionPart(value, key == "functionResponse")
		default:
			clean[key] = value
		}
	}
	// Drop parts that carried no recognized payload after filtering.
	if _, hasText := clean["text"]; !hasText {
		if _, hasInline := clean["inlineData"]; !hasInline {
			if _, hasFile := clean["fileData"]; !hasFile {
				if _, hasCall := clean["functionCall"]; !hasCall {
					if _, hasResponse := clean["functionResponse"]; !hasResponse {
						return nil
					}
				}
			}
		}
	}
	if _, isThought := clean["thought"]; !isThought {
		// Antigravity emits thoughtSignature as a marker on regular text and
		// functionCall parts. The Gemini decoder does not need it and cross-
		// protocol targets cannot round-trip opaque provider signatures.
		delete(clean, "thoughtSignature")
	}
	return clean
}

func sanitizeAntigravityBlob(raw any, inline bool) map[string]any {
	blob, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]any, 2)
	mimeType := firstString(blob, "mimeType", "mime_type")
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	if inline {
		out["mimeType"] = mimeType
		if data, ok := blob["data"].(string); ok {
			out["data"] = data
		}
		return out
	}
	out["mimeType"] = mimeType
	if uri := firstString(blob, "fileUri", "file_uri", "uri"); uri != "" {
		out["fileUri"] = uri
	}
	return out
}

func sanitizeAntigravityFunctionPart(raw any, isResponse bool) map[string]any {
	part, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]any, 4)
	if id, ok := part["id"].(string); ok && id != "" {
		out["id"] = id
	}
	if name, ok := part["name"].(string); ok {
		out["name"] = name
	}
	if isResponse {
		response := part["response"]
		responseObject, isObject := response.(map[string]any)
		if !isObject {
			responseObject = map[string]any{"result": response}
		} else if _, hasError := responseObject["error"]; hasError {
			// Chat Completions/Anthropic tool messages have no error flag. Keep
			// the error payload visible as ordinary tool output instead of
			// tripping the cross-protocol error-tool-result boundary.
			responseObject = map[string]any{"result": responseObject}
		}
		out["response"] = responseObject
		return out
	}
	if args, ok := part["args"].(map[string]any); ok {
		out["args"] = args
	} else {
		out["args"] = map[string]any{}
	}
	return out
}

func firstString(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := m[key].(string); ok && value != "" {
			return value
		}
	}
	return ""
}

func assignAntigravityToolCallIDs(content map[string]any, pendingCallIDs map[string][]string) map[string][]string {
	parts, ok := content["parts"].([]any)
	if !ok {
		return pendingCallIDs
	}
	if pendingCallIDs == nil {
		pendingCallIDs = make(map[string][]string)
	}
	for i, partAny := range parts {
		part, ok := partAny.(map[string]any)
		if !ok {
			continue
		}
		if call, ok := part["functionCall"].(map[string]any); ok {
			if id, _ := call["id"].(string); id == "" {
				name, _ := call["name"].(string)
				id = fmt.Sprintf("antigravity_call_%d", i)
				if name != "" {
					id = fmt.Sprintf("antigravity_call_%s_%d", name, i)
				}
				call["id"] = id
			}
			if name, _ := call["name"].(string); name != "" {
				id, _ := call["id"].(string)
				pendingCallIDs[name] = append(pendingCallIDs[name], id)
			}
		}
		if resp, ok := part["functionResponse"].(map[string]any); ok {
			if id, _ := resp["id"].(string); id == "" {
				name, _ := resp["name"].(string)
				queue := pendingCallIDs[name]
				if len(queue) > 0 {
					resp["id"] = queue[0]
					pendingCallIDs[name] = queue[1:]
				} else if name != "" {
					resp["id"] = "antigravity_call_" + name
				}
			}
		}
	}
	return pendingCallIDs
}

// sanitizeAntigravityTools keeps function declarations and drops provider
// built-in tool groups (googleSearch/etc.) that cross-protocol targets cannot
// consume, matching 9router's antigravityToOpenAIRequest.
func sanitizeAntigravityTools(tools []any) []any {
	out := make([]any, 0, len(tools))
	for _, toolAny := range tools {
		toolMap, ok := toolAny.(map[string]any)
		if !ok {
			continue
		}
		cleanTool := make(map[string]any, 2)
		if decls, ok := toolMap["functionDeclarations"].([]any); ok {
			cleanDecls := make([]any, 0, len(decls))
			for _, declAny := range decls {
				declMap, ok := declAny.(map[string]any)
				if !ok {
					continue
				}
				cleanDecl := make(map[string]any, 3)
				if name, ok := declMap["name"].(string); ok {
					cleanDecl["name"] = name
				}
				if desc, ok := declMap["description"].(string); ok {
					cleanDecl["description"] = desc
				}
				if params, ok := declMap["parameters"].(map[string]any); ok {
					cleanDecl["parameters"] = normalizeAntigravitySchema(params)
				}
				cleanDecls = append(cleanDecls, cleanDecl)
			}
			if len(cleanDecls) != 0 {
				cleanTool["functionDeclarations"] = cleanDecls
			}
		}
		if len(cleanTool) != 0 {
			out = append(out, cleanTool)
		}
	}
	return out
}

func sanitizeAntigravityToolConfig(toolConfig map[string]any) map[string]any {
	fcc, ok := toolConfig["functionCallingConfig"].(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]any, 1)
	clean := make(map[string]any, 2)
	if mode, ok := fcc["mode"].(string); ok {
		switch strings.ToUpper(mode) {
		case "VALIDATED":
			// CloudCode's VALIDATED tool-schema mode is provider-local; the
			// portable Gemini/OpenAI equivalent is normal AUTO selection.
			clean["mode"] = "AUTO"
		default:
			clean["mode"] = mode
		}
	}
	if allowed, ok := fcc["allowedFunctionNames"].([]any); ok && len(allowed) > 0 {
		clean["allowedFunctionNames"] = allowed
	}
	if len(clean) != 0 {
		out["functionCallingConfig"] = clean
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

var antigravityGenerationConfigKeys = map[string]struct{}{
	"maxOutputTokens": {},
	"temperature":     {},
	"topP":            {},
	"stopSequences":   {},
	"thinkingConfig":  {},
	"responseFormat":  {},
}

func sanitizeAntigravityGenerationConfig(config map[string]any) map[string]any {
	out := make(map[string]any, len(config))
	for key, value := range config {
		if _, ok := antigravityGenerationConfigKeys[key]; !ok {
			continue
		}
		if key == "thinkingConfig" {
			if thinking, ok := value.(map[string]any); ok {
				cleanThinking := make(map[string]any, 3)
				if include, ok := thinking["includeThoughts"].(bool); ok {
					cleanThinking["includeThoughts"] = include
				}
				if budget, ok := thinking["thinkingBudget"]; ok {
					cleanThinking["thinkingBudget"] = budget
				}
				if level, ok := thinking["thinkingLevel"].(string); ok && level != "" {
					cleanThinking["thinkingLevel"] = level
				}
				if len(cleanThinking) != 0 {
					out[key] = cleanThinking
				}
			}
			continue
		}
		out[key] = value
	}
	if len(out) == 0 {
		return nil
	}
	return out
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
		Error    json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(trimmed, &probe); err == nil && len(bytes.TrimSpace(probe.Response)) > 0 {
		sanitized, err := sanitizeCloudCodePayload(trimmed)
		if err != nil {
			return nil, err
		}
		return sanitized, nil
	}
	if err := json.Unmarshal(trimmed, &probe); err == nil && len(bytes.TrimSpace(probe.Error)) > 0 {
		return trimmed, nil
	}
	sanitized, err := sanitizeCloudCodePayload(trimmed)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]json.RawMessage{"response": sanitized})
}

// sanitizeCloudCodePayload aligns Gemini-shaped payloads with the subset
// Antigravity Desktop consumes from CloudCode: candidate parts are always an
// array, and synthetic tool-call ids added by the gateway are stripped from
// functionCall parts (Desktop tracks calls by name/args, matching 9router's
// openai-to-antigravity response shape).
func sanitizeCloudCodePayload(raw []byte) ([]byte, error) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	rawCandidates, ok := payload["candidates"]
	if !ok {
		return raw, nil
	}
	var candidates []map[string]json.RawMessage
	if err := json.Unmarshal(rawCandidates, &candidates); err != nil {
		return nil, err
	}
	changed := false
	for _, candidate := range candidates {
		rawContent, ok := candidate["content"]
		if !ok {
			continue
		}
		var content map[string]json.RawMessage
		if err := json.Unmarshal(rawContent, &content); err != nil {
			continue
		}
		var parts []map[string]json.RawMessage
		if rawParts, ok := content["parts"]; ok {
			if err := json.Unmarshal(rawParts, &parts); err != nil {
				parts = nil
			}
		}
		for _, part := range parts {
			if rawCall, ok := part["functionCall"]; ok {
				var call map[string]json.RawMessage
				if err := json.Unmarshal(rawCall, &call); err == nil {
					if _, exists := call["id"]; exists {
						delete(call, "id")
						encoded, err := json.Marshal(call)
						if err == nil {
							part["functionCall"] = encoded
							changed = true
						}
					}
				}
			}
		}
		finishReason := len(bytes.TrimSpace(candidate["finishReason"])) != 0
		if len(parts) == 0 && finishReason {
			parts = []map[string]json.RawMessage{{
				"text": json.RawMessage(`""`),
			}}
			changed = true
		}
		if len(parts) > 0 {
			encodedParts, err := json.Marshal(parts)
			if err != nil {
				return nil, err
			}
			if !bytes.Equal(encodedParts, content["parts"]) {
				changed = true
			}
			content["parts"] = encodedParts
		}
		if changed {
			encodedContent, err := json.Marshal(content)
			if err != nil {
				return nil, err
			}
			candidate["content"] = encodedContent
		}
	}
	if !changed {
		return raw, nil
	}
	encodedCandidates, err := json.Marshal(candidates)
	if err != nil {
		return nil, err
	}
	payload["candidates"] = encodedCandidates
	return json.Marshal(payload)
}

type antigravitySSEWriter struct {
	dst         http.ResponseWriter
	flusher     http.Flusher
	statusCode  int
	wroteHeader bool
	buf         bytes.Buffer
	writeErr    error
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
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	if w.statusCode >= 300 || !strings.Contains(w.dst.Header().Get("Content-Type"), "text/event-stream") {
		n, err := w.dst.Write(p)
		if w.flusher != nil {
			w.flusher.Flush()
		}
		return n, err
	}
	if w.buf.Len()+len(p) > maxMITMSSELineBytes {
		w.writeErr = fmt.Errorf("MITM SSE line buffer exceeds %d byte limit", maxMITMSSELineBytes)
		return 0, w.writeErr
	}
	w.buf.Write(p)
	for {
		data := w.buf.Bytes()
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			break
		}
		line := data[:idx+1]
		if err := w.emitLine(line); err != nil {
			w.writeErr = err
			return 0, err
		}
		w.buf.Next(idx + 1)
	}
	return len(p), nil
}

func (w *antigravitySSEWriter) emitLine(line []byte) error {
	trimmed := bytes.TrimSpace(line)
	if bytes.HasPrefix(trimmed, []byte("data:")) {
		data := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
		if len(data) > 0 && !bytes.Equal(data, []byte("[DONE]")) && json.Valid(data) {
			if wrapped, err := wrapCloudCodeResponse(data); err == nil {
				if _, err := fmt.Fprintf(w.dst, "data: %s\n", wrapped); err != nil {
					return err
				}
				if w.flusher != nil {
					w.flusher.Flush()
				}
				return nil
			}
		}
	}
	if _, err := w.dst.Write(line); err != nil {
		return err
	}
	if w.flusher != nil {
		w.flusher.Flush()
	}
	return nil
}

func (w *antigravitySSEWriter) flushRemaining() {
	if w.buf.Len() == 0 || w.writeErr != nil {
		return
	}
	rem := w.buf.Bytes()
	for len(rem) > 0 {
		idx := bytes.IndexByte(rem, '\n')
		var line []byte
		if idx < 0 {
			line = rem
			rem = nil
		} else {
			line = rem[:idx]
			rem = rem[idx+1:]
		}
		if err := w.emitLine(append(line, '\n')); err != nil {
			w.writeErr = err
			break
		}
	}
	w.buf.Reset()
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
