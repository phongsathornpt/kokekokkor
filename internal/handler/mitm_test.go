package handler

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
)

func TestMITMHealthAndCopilotIntercept(t *testing.T) {
	var seenPath string
	var seenModel string
	openAI := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		seenModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1"}`))
	})

	h := NewMITMHandler(MITMOptions{
		OpenAI: openAI,
		Aliases: func(tool domainmitm.Tool) map[string]string {
			if tool == domainmitm.ToolCopilot {
				return map[string]string{"gpt-4o": "custom-gpt-route"}
			}
			return nil
		},
	})

	// Health check
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/_mitm_health", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("health = (%d, %q)", rec.Code, rec.Body.String())
	}

	// Copilot chat/completions intercept
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "https://api.individual.githubcopilot.com/chat/completions",
		strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	req.Host = "api.individual.githubcopilot.com"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("copilot status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if seenPath != "/v1/chat/completions" || seenModel != "custom-gpt-route" {
		t.Fatalf("seenPath=%q seenModel=%q", seenPath, seenModel)
	}
}

func TestMITMAntigravityEnvelopeAndStream(t *testing.T) {
	var seenPath string
	var seenInner []byte
	gemini := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenInner, _ = io.ReadAll(r.Body)
		if strings.Contains(r.URL.Path, ":streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hello\"}]}}]}\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`))
	})

	h := NewMITMHandler(MITMOptions{
		Gemini: gemini,
		Aliases: func(tool domainmitm.Tool) map[string]string {
			return map[string]string{"gemini-3.8-flash-medium": "my-gemini-route"}
		},
	})

	payload := `{
		"project":"p1",
		"model":"gemini-3.8-flash-medium",
		"userAgent":"antigravity",
		"request":{
			"contents":[{"role":"user","parts":[{"text":"hi"}]}],
			"tools":[{"functionDeclarations":[{"name":"read","parameters":{"type":"OBJECT","enumDescriptions":["x"],"properties":{"path":{"type":"STRING"}}}}]}]
		}
	}`

	// Buffered :generateContent
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "https://daily-cloudcode-pa.googleapis.com/v1internal:generateContent", strings.NewReader(payload))
	req.Host = "daily-cloudcode-pa.googleapis.com"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("antigravity buffered status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if seenPath != "/v1beta/models/my-gemini-route:generateContent" {
		t.Fatalf("seenPath = %q", seenPath)
	}
	if !strings.Contains(string(seenInner), `"type":"object"`) || strings.Contains(string(seenInner), "enumDescriptions") {
		t.Fatalf("expected normalized schema, got %s", string(seenInner))
	}
	if !strings.Contains(rec.Body.String(), `"response":`) {
		t.Fatalf("expected CloudCode response wrapper, got %s", rec.Body.String())
	}

	// Streaming :streamGenerateContent
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse", strings.NewReader(payload))
	req.Host = "daily-cloudcode-pa.googleapis.com"
	h.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `data: {"response":{"candidates"`) {
		t.Fatalf("expected wrapped SSE event, got %s", rec.Body.String())
	}
}

func TestMITMKiroEventStreamEncoding(t *testing.T) {
	openAI := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: {\"id\":\"1\",\"model\":\"claude-sonnet-4\",\"choices\":[{\"delta\":{\"content\":\"<thinking>plan</thinking>hello\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"1\",\"model\":\"claude-sonnet-4\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	})

	h := NewMITMHandler(MITMOptions{
		OpenAI: openAI,
		Aliases: func(tool domainmitm.Tool) map[string]string {
			return map[string]string{"claude-sonnet-4": "mapped-claude"}
		},
	})

	cwBody := `{"conversationState":{"currentMessage":{"userInputMessage":{"content":"hi","modelId":"claude-sonnet-4"}}}}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "https://runtime.us-east-1.kiro.dev/", strings.NewReader(cwBody))
	req.Host = "runtime.us-east-1.kiro.dev"
	req.Header.Set("X-Amz-Target", "KiroRuntimeService.GenerateAssistantResponse")
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("kiro status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/vnd.amazon.eventstream" {
		t.Fatalf("Content-Type = %q", ct)
	}

	raw := rec.Body.Bytes()
	events := parseEventStreamFramesForTest(t, raw)
	want := []string{"initial-response", "reasoningContentEvent", "assistantResponseEvent", "messageStopEvent", "usageEvent"}
	if len(events) != len(want) {
		t.Fatalf("got events %v, want %v", events, want)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("event[%d] = %q, want %q (all=%v)", i, events[i], want[i], events)
		}
	}

	// Binary EventStream continuation frame should not be treated as JSON (goes to passthrough -> 502 since no passthrough set).
	binFrame := raw[:binary.BigEndian.Uint32(raw[0:4])]
	if !isBinaryEventStream(binFrame) {
		t.Fatal("expected encoded frame to be recognized as binary EventStream")
	}
}

func parseEventStreamFramesForTest(t *testing.T, raw []byte) []string {
	t.Helper()
	var events []string
	off := 0
	for off < len(raw) {
		if off+16 > len(raw) {
			t.Fatalf("truncated frame at offset %d", off)
		}
		totalLen := int(binary.BigEndian.Uint32(raw[off : off+4]))
		headersLen := int(binary.BigEndian.Uint32(raw[off+4 : off+8]))
		preludeCRC := binary.BigEndian.Uint32(raw[off+8 : off+12])
		if got := crc32.ChecksumIEEE(raw[off : off+8]); got != preludeCRC {
			t.Fatalf("prelude CRC mismatch: got %x want %x", got, preludeCRC)
		}
		if off+totalLen > len(raw) {
			t.Fatalf("frame length %d exceeds buffer %d", totalLen, len(raw)-off)
		}
		msgCRC := binary.BigEndian.Uint32(raw[off+totalLen-4 : off+totalLen])
		if got := crc32.ChecksumIEEE(raw[off : off+totalLen-4]); got != msgCRC {
			t.Fatalf("message CRC mismatch: got %x want %x", got, msgCRC)
		}
		hdrBytes := raw[off+12 : off+12+headersLen]
		hOff := 0
		for hOff < len(hdrBytes) {
			nLen := int(hdrBytes[hOff])
			hOff++
			name := string(hdrBytes[hOff : hOff+nLen])
			hOff += nLen
			hOff++ // type byte (7)
			vLen := int(binary.BigEndian.Uint16(hdrBytes[hOff : hOff+2]))
			hOff += 2
			val := string(hdrBytes[hOff : hOff+vLen])
			hOff += vLen
			if name == ":event-type" {
				events = append(events, val)
			}
		}
		off += totalLen
	}
	return events
}

func TestMITMPassthroughWithBypassServer(t *testing.T) {
	var gotHost string
	var gotUA string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotUA = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	pt := NewMITMPassthrough(nil, "")
	// Use upstream's test TLS client transport so self-signed httptest cert verifies cleanly.
	pt.transport = upstream.Client().Transport.(*http.Transport)

	h := NewMITMHandler(MITMOptions{Passthrough: pt})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, upstream.URL+"/v1internal:fetchUserInfo", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("User-Agent", "antigravity/hub/1.0.0 darwin/arm64")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("passthrough status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if gotHost == "" || gotUA != "antigravity/hub/1.0.0 darwin/arm64" {
		t.Fatalf("gotHost=%q gotUA=%q", gotHost, gotUA)
	}
}

type fakeMITMAdmin struct {
	certPath string
	aliases  map[domainmitm.Tool]map[string]string
}

func (f *fakeMITMAdmin) Status(context.Context) domainmitm.Status {
	return domainmitm.Status{
		CertExists: f.certPath != "",
		CertPath:   f.certPath,
		DNSStatus:  map[domainmitm.Tool]bool{},
	}
}
func (f *fakeMITMAdmin) AllAliases(context.Context) (map[domainmitm.Tool]map[string]string, error) {
	return f.aliases, nil
}
func (f *fakeMITMAdmin) SetAliases(_ context.Context, tool domainmitm.Tool, m map[string]string) error {
	f.aliases[tool] = m
	return nil
}
func (f *fakeMITMAdmin) Start(context.Context) error                           { return nil }
func (f *fakeMITMAdmin) Stop(context.Context) error                            { return nil }
func (f *fakeMITMAdmin) TrustCert(context.Context) error                       { return nil }
func (f *fakeMITMAdmin) EnableToolDNS(context.Context, domainmitm.Tool) error  { return nil }
func (f *fakeMITMAdmin) DisableToolDNS(context.Context, domainmitm.Tool) error { return nil }
func (f *fakeMITMAdmin) Tools() []domainmitm.ToolInfo                          { return domainmitm.AllTools() }

func TestMITMAntigravityGzipSanitizationAndResponseShape(t *testing.T) {
	var seenPath string
	var seenInner []byte
	var seenEncoding string
	gemini := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenEncoding = r.Header.Get("Content-Encoding")
		seenInner, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"functionCall":{"id":"call_synthetic","name":"read_file","args":{"path":"a.go"}}}],"role":"model"},"finishReason":"STOP"}]}`))
	})
	h := NewMITMHandler(MITMOptions{
		Gemini: gemini,
		Aliases: func(tool domainmitm.Tool) map[string]string {
			return map[string]string{"gemini-3.8-flash-medium": "mapped-route"}
		},
	})
	payload := []byte(`{
		"project":"p1","model":"gemini-3.8-flash-medium","userAgent":"antigravity","requestType":"agent",
		"metadata":{"ideName":"Antigravity","ideVersion":"2.41.3"},
		"request":{
			"contents":[
				{"role":"user","parts":[{"text":"read"}]},
				{"role":"model","parts":[{"thought":true,"text":"thinking","thoughtSignature":"sig"},{"functionCall":{"name":"read_file","args":{"path":"a.go"}},"thoughtSignature":"sig2"}]},
				{"role":"user","parts":[{"functionResponse":{"name":"read_file","response":{"result":"ok"}}}]}
			],
			"tools":[{"functionDeclarations":[{"name":"read_file","parameters":{"type":"OBJECT","enumDescriptions":["x"],"properties":{"path":{"type":"STRING"}}}}]}],
			"toolConfig":{"functionCallingConfig":{"mode":"VALIDATED"}},
			"generationConfig":{"thinkingLevel":"high","thinkingConfig":{"thinkingLevel":"high","includeThoughts":true}}
		},
		"sessionId":"sess-1",
		"safetySettings":[{"category":"HARM_CATEGORY_HATE_SPEECH","threshold":"OFF"}]
	}`)
	var compressed bytes.Buffer
	zw := gzip.NewWriter(&compressed)
	_, _ = zw.Write(payload)
	_ = zw.Close()
	req := httptest.NewRequest(http.MethodPost, "https://daily-cloudcode-pa.googleapis.com/v1internal:generateContent", &compressed)
	req.Host = "daily-cloudcode-pa.googleapis.com"
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if seenPath != "/v1beta/models/mapped-route:generateContent" {
		t.Fatalf("path = %q", seenPath)
	}
	if seenEncoding != "" {
		t.Fatalf("upstream Content-Encoding = %q, want empty", seenEncoding)
	}
	var inner map[string]any
	if err := json.Unmarshal(seenInner, &inner); err != nil {
		t.Fatalf("inner body is not JSON: %v (%s)", err, seenInner)
	}
	if _, ok := inner["sessionId"]; ok {
		t.Fatalf("inner body leaked sessionId: %s", seenInner)
	}
	if _, ok := inner["safetySettings"]; ok {
		t.Fatalf("inner body leaked safetySettings: %s", seenInner)
	}
	toolConfig, _ := inner["toolConfig"].(map[string]any)
	fcc, _ := toolConfig["functionCallingConfig"].(map[string]any)
	if fcc["mode"] != "AUTO" {
		t.Fatalf("tool mode = %v, want AUTO", fcc["mode"])
	}
	contents, _ := inner["contents"].([]any)
	if len(contents) != 3 {
		t.Fatalf("contents len = %d, want 3", len(contents))
	}
	modelContent, _ := contents[1].(map[string]any)
	modelParts, _ := modelContent["parts"].([]any)
	if len(modelParts) != 1 {
		t.Fatalf("model parts len = %d, want thought part stripped", len(modelParts))
	}
	callPart, _ := modelParts[0].(map[string]any)
	call, _ := callPart["functionCall"].(map[string]any)
	if _, hasSignature := callPart["thoughtSignature"]; hasSignature {
		t.Fatalf("functionCall part kept thoughtSignature: %v", callPart)
	}
	responseContent, _ := contents[2].(map[string]any)
	responseParts, _ := responseContent["parts"].([]any)
	responsePart, _ := responseParts[0].(map[string]any)
	functionResponse, _ := responsePart["functionResponse"].(map[string]any)
	if call["id"] == "" || functionResponse["id"] != call["id"] {
		t.Fatalf("tool ids not paired: call=%v response=%v", call, functionResponse)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"response":`) || !strings.Contains(body, `"finishReason":"STOP"`) {
		t.Fatalf("response not wrapped as expected: %s", body)
	}
	if strings.Contains(body, `"id":"call_synthetic"`) {
		t.Fatalf("response functionCall id should be stripped: %s", body)
	}
}

func TestAdminMITMAliasesAndRootCADownload(t *testing.T) {
	certFile := filepath.Join(t.TempDir(), "rootCA.crt")
	if err := os.WriteFile(certFile, []byte("FAKE-CERT"), 0o644); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	mitmStub := &fakeMITMAdmin{
		certPath: certFile,
		aliases:  map[domainmitm.Tool]map[string]string{},
	}
	h, err := NewManageable(domaincatalog.Snapshot{}, nil, nil, nil, nil, nil, mitmStub)
	if err != nil {
		t.Fatalf("NewManageable: %v", err)
	}

	// Add alias
	form := url.Values{"tool": {"copilot"}, "alias": {"gpt-4o"}, "target": {"route-1"}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/mitm/aliases/add", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("add alias status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if mitmStub.aliases[domainmitm.ToolCopilot]["gpt-4o"] != "route-1" {
		t.Fatalf("expected alias saved, got %+v", mitmStub.aliases)
	}

	// Render full /admin/mitm HTML with active alias and ensure template executes completely through footer.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin/mitm", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin status = %d", rec.Code)
	}
	rendered := rec.Body.String()
	if !strings.Contains(rendered, `gpt-4o`) || !strings.Contains(rendered, `Remove`) || !strings.Contains(rendered, `Kiro`) || !strings.Contains(rendered, `</html>`) {
		t.Fatalf("expected complete rendered HTML with active alias, Remove button, Kiro card, and closing </html>")
	}

	// Delete alias
	delForm := url.Values{"tool": {"copilot"}, "alias": {"gpt-4o"}}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/mitm/aliases/delete", strings.NewReader(delForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete alias status = %d", rec.Code)
	}
	if _, ok := mitmStub.aliases[domainmitm.ToolCopilot]["gpt-4o"]; ok {
		t.Fatal("expected alias to be removed")
	}

	// Download Root CA
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin/mitm/root-ca.crt", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "FAKE-CERT" {
		t.Fatalf("root-ca download = (%d, %q)", rec.Code, rec.Body.String())
	}

	// Multi-view sub-routes
	for _, route := range []string{"/admin", "/admin/providers", "/admin/routes", "/admin/mitm", "/admin/diagnostics"} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, route, nil)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "</html>") {
			t.Fatalf("GET %s = (%d, truncated=%v)", route, rec.Code, !strings.Contains(rec.Body.String(), "</html>"))
		}
	}

	// Provider connectivity test
	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer probeSrv.Close()

	hProbe, err := NewManageable(domaincatalog.Snapshot{
		Providers: []domaincatalog.Provider{
			{ID: "probe-p", Protocol: "openai", BaseURL: probeSrv.URL, Enabled: true},
		},
	}, nil, nil, nil, nil, nil, mitmStub)
	if err != nil {
		t.Fatalf("NewManageable probe: %v", err)
	}
	testForm := url.Values{"provider_id": {"probe-p"}}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/providers/test", strings.NewReader(testForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	hProbe.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "reachable") {
		t.Fatalf("provider test = (%d, %q)", rec.Code, rec.Body.String())
	}
}

func TestMITMPassthroughStreamsWithoutBuffering(t *testing.T) {
	firstChunkArrived := make(chan struct{})
	var seenBody string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, len("chunk-1"))
		if _, err := io.ReadFull(r.Body, buf); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if string(buf) == "chunk-1" {
			close(firstChunkArrived)
		}
		rest, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		seenBody = string(buf) + string(rest)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	upstreamURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	pt := NewMITMPassthrough(nil, "")
	pt.transport = upstream.Client().Transport.(*http.Transport).Clone()

	h := NewMITMHandler(MITMOptions{Passthrough: pt})
	pr, pw := io.Pipe()
	req := httptest.NewRequest(http.MethodPost, "https://"+upstreamURL.Host+"/upload", pr)
	req.Host = upstreamURL.Host
	req.ContentLength = -1
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(rec, req)
	}()

	if _, err := pw.Write([]byte("chunk-1")); err != nil {
		t.Fatal(err)
	}
	// If MITMHandler called ReplayBody to buffer until EOF, upstream would never
	// receive chunk-1 before pw.Close().
	<-firstChunkArrived
	if _, err := pw.Write([]byte("-chunk-2")); err != nil {
		t.Fatal(err)
	}
	if err := pw.Close(); err != nil {
		t.Fatal(err)
	}
	<-done

	if rec.Code != http.StatusOK || seenBody != "chunk-1-chunk-2" {
		t.Fatalf("status=%d seenBody=%q body=%q", rec.Code, seenBody, rec.Body.String())
	}
}

func TestKiroExtractThinkingSplitTags(t *testing.T) {
	var state kiroStreamState
	if think, plain := state.extractThinking("plain text without tags"); think != "" || plain != "plain text without tags" {
		t.Fatalf("plain = (%q, %q)", think, plain)
	}
	if think, plain := state.extractThinking("before <think>part1</thi"); think != "" || plain != "before" {
		t.Fatalf("chunk1 = (%q, %q)", think, plain)
	}
	if think, plain := state.extractThinking("nk> after"); think != "part1" || plain != "after" {
		t.Fatalf("chunk2 = (%q, %q)", think, plain)
	}
	if think, plain := state.extractThinking("next <thinking>deep</thinking> done"); think != "deep" || plain != "nextdone" {
		t.Fatalf("inline = (%q, %q)", think, plain)
	}
}
