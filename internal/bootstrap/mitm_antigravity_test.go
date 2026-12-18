package bootstrap

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/config"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/credential"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/repository"
	"github.com/phongsathornpt/kokekokkor/internal/security/mitmcert"
	"github.com/phongsathornpt/kokekokkor/internal/security/secretbox"
)

func TestMITMServerAntigravityDesktopEndToEnd(t *testing.T) {
	var openAIReq string
	openAIUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		openAIReq = string(raw)
		if strings.Contains(openAIReq, `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `data: {"id":"chatcmpl-1","model":"gpt-4o-mini","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"plan"}}]}`+"\n\n")
			_, _ = io.WriteString(w, `data: {"id":"chatcmpl-1","model":"gpt-4o-mini","choices":[{"index":0,"delta":{"content":"hello"}}]}`+"\n\n")
			_, _ = io.WriteString(w, `data: {"id":"chatcmpl-1","model":"gpt-4o-mini","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(openAIReq, "use-tool") {
			_, _ = io.WriteString(w, `{"id":"chatcmpl-tool","object":"chat.completion","model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.go\"}"}}]},"finish_reason":"tool_calls"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","reasoning_content":"plan","content":"hi"},"finish_reason":"stop"}]}`)
	}))
	defer openAIUpstream.Close()

	var anthropicReq string
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		anthropicReq = string(raw)
		if strings.Contains(anthropicReq, `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `event: message_start`+"\n"+`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[]}}`+"\n\n")
			_, _ = io.WriteString(w, `event: content_block_start`+"\n"+`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`+"\n\n")
			_, _ = io.WriteString(w, `event: content_block_delta`+"\n"+`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan"}}`+"\n\n")
			_, _ = io.WriteString(w, `event: content_block_stop`+"\n"+`data: {"type":"content_block_stop","index":0}`+"\n\n")
			_, _ = io.WriteString(w, `event: content_block_start`+"\n"+`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`+"\n\n")
			_, _ = io.WriteString(w, `event: content_block_delta`+"\n"+`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"hello"}}`+"\n\n")
			_, _ = io.WriteString(w, `event: content_block_stop`+"\n"+`data: {"type":"content_block_stop","index":1}`+"\n\n")
			_, _ = io.WriteString(w, `event: message_delta`+"\n"+`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}`+"\n\n")
			_, _ = io.WriteString(w, `event: message_stop`+"\n"+`data: {"type":"message_stop"}`+"\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"thinking","thinking":"plan"},{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer anthropicUpstream.Close()

	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe port: %v", err)
	}
	mitmAddr := probe.Addr().String()
	_ = probe.Close()

	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "kokekokkor.db")
	rawKey := make([]byte, 32)
	for i := range rawKey {
		rawKey[i] = byte(i + 1)
	}
	t.Setenv("KOKEKOKKOR_CREDENTIAL_KEYS_JSON", fmt.Sprintf(`{"v1":"%s"}`, base64.StdEncoding.EncodeToString(rawKey)))
	t.Setenv("KOKEKOKKOR_CREDENTIAL_ACTIVE_KEY_VERSION", "v1")

	seedStore, err := repository.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("repository.Open: %v", err)
	}
	if err := seedStore.Replace(context.Background(), domaincatalog.Snapshot{
		Providers: []domaincatalog.Provider{
			{ID: "mock-openai", Protocol: provider.ProtocolOpenAI, BaseURL: openAIUpstream.URL, Enabled: true},
			{ID: "mock-anthropic", Protocol: provider.ProtocolAnthropic, BaseURL: anthropicUpstream.URL, Enabled: true},
		},
		Defaults: map[provider.Protocol]string{
			provider.ProtocolOpenAI:    "mock-openai",
			provider.ProtocolAnthropic: "mock-anthropic",
		},
		Routes: map[string][]domaincatalog.RouteTarget{
			"ag-openai": {{ProviderID: "mock-openai", Model: "gpt-4o-mini"}},
			"ag-claude": {{ProviderID: "mock-anthropic", Model: "claude-test"}},
		},
	}); err != nil {
		t.Fatalf("seed catalog: %v", err)
	}
	keyring, err := secretbox.NewKeyring("v1", map[string][]byte{"v1": rawKey})
	if err != nil {
		t.Fatalf("secretbox.NewKeyring: %v", err)
	}
	seedCredentials, err := seedStore.Credentials(context.Background(), keyring)
	if err != nil {
		t.Fatalf("seedStore.Credentials: %v", err)
	}
	if err := seedCredentials.Put(context.Background(), credential.Ref{ProviderID: "mock-openai", Kind: credential.KindAPIKey}, []byte("sk-test")); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	if err := seedCredentials.Put(context.Background(), credential.Ref{ProviderID: "mock-anthropic", Kind: credential.KindAPIKey}, []byte("sk-ant")); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	if err := seedStore.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}

	cfg := config.Config{
		HTTP:        config.HTTP{Addr: "127.0.0.1:0", ShutdownTimeout: 5 * time.Second},
		DatabaseDSN: dbPath,
		DataDir:     dataDir,
		MITM: config.MITM{
			Enabled:    false,
			ListenAddr: mitmAddr,
			DataDir:    dataDir,
		},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app, err := New(cfg, logger)
	if err != nil {
		t.Fatalf("bootstrap.New: %v", err)
	}
	defer app.Close()
	ctx := context.Background()
	if err := app.mitmService.SetAliases(ctx, domainmitm.ToolAntigravity, map[string]string{
		"gemini-3.8-flash-medium": "ag-openai",
		"gemini-3.8-flash-high":   "ag-claude",
	}); err != nil {
		t.Fatalf("SetAliases: %v", err)
	}
	certs := mitmcert.NewManager(filepath.Join(dataDir, "mitm"))
	if _, err := certs.EnsureRootCA(); err != nil {
		t.Fatalf("EnsureRootCA: %v", err)
	}
	if err := app.mitmService.Start(ctx); err != nil {
		t.Fatalf("mitmService.Start: %v", err)
	}
	defer func() { _ = app.mitmService.Stop(ctx) }()

	caPEM, _ := os.ReadFile(certs.CertPath())
	block, _ := pem.Decode(caPEM)
	caCert, _ := x509.ParseCertificate(block.Bytes)
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	client := &http.Client{Transport: &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{RootCAs: pool, ServerName: "daily-cloudcode-pa.googleapis.com"},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, mitmAddr)
		},
	}}
	send := func(t *testing.T, payload []byte, stream bool, gzipBody bool) (int, string, string) {
		t.Helper()
		path := "/v1internal:generateContent"
		if stream {
			path = "/v1internal:streamGenerateContent?alt=sse"
		}
		var body io.Reader = bytes.NewReader(payload)
		if gzipBody {
			var buf bytes.Buffer
			zw := gzip.NewWriter(&buf)
			if _, err := zw.Write(payload); err != nil {
				t.Fatalf("gzip payload: %v", err)
			}
			if err := zw.Close(); err != nil {
				t.Fatalf("close gzip payload: %v", err)
			}
			body = bytes.NewReader(buf.Bytes())
		}
		req, _ := http.NewRequest(http.MethodPost, "https://daily-cloudcode-pa.googleapis.com"+path, body)
		req.Header.Set("Content-Type", "application/json")
		if gzipBody {
			req.Header.Set("Content-Encoding", "gzip")
		}
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("User-Agent", "antigravity/hub/2.41.3 darwin/arm64")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw), resp.Proto
	}

	payload := func(model, userText string) []byte {
		return []byte(fmt.Sprintf(`{
			"project":"p1",
			"model":%q,
			"userAgent":"antigravity",
			"requestType":"agent",
			"requestId":"agent/abc/123/def/1",
			"metadata":{"ideName":"Antigravity","ideVersion":"2.41.3"},
			"request":{
				"contents":[
					{"role":"user","parts":[{"text":%q}]},
					{"role":"model","parts":[{"thought":true,"text":"thinking...","thoughtSignature":"sig1"},{"functionCall":{"name":"read_file","args":{"path":"a.go"}},"thoughtSignature":"sig2"}]},
					{"role":"user","parts":[{"functionResponse":{"name":"read_file","response":{"result":"ok"}}}]}
				],
				"systemInstruction":{"parts":[{"text":"sys"}]},
				"tools":[{"functionDeclarations":[{"name":"read_file","parameters":{"type":"OBJECT","enumDescriptions":["x"],"properties":{"path":{"type":"STRING"}}}}]}],
				"toolConfig":{"functionCallingConfig":{"mode":"VALIDATED"}},
				"generationConfig":{"thinkingConfig":{"thinkingLevel":"high","includeThoughts":true},"maxOutputTokens":10000,"temperature":1.0,"topP":0.95,"topK":40},
				"sessionId":"sess-1",
				"safetySettings":[{"category":"HARM_CATEGORY_HATE_SPEECH","threshold":"OFF"}]
			}
		}`, model, userText))
	}

	t.Run("openai buffered", func(t *testing.T) {
		status, body, proto := send(t, payload("gemini-3.8-flash-medium", "read file"), false, false)
		if status != http.StatusOK || proto != "HTTP/2.0" {
			t.Fatalf("status=%d proto=%s body=%s", status, proto, body)
		}
		for _, want := range []string{`"response"`, `"thought":true`, `"text":"plan"`, `"text":"hi"`, `"finishReason":"STOP"`} {
			if !strings.Contains(body, want) {
				t.Fatalf("response missing %s: %s", want, body)
			}
		}
		for _, want := range []string{`"reasoning_effort":"high"`, `"tool_choice":"auto"`, `"type":"string"`, `"tool_call_id":"antigravity_call_read_file_0"`} {
			if !strings.Contains(openAIReq, want) {
				t.Fatalf("upstream request missing %s: %s", want, openAIReq)
			}
		}
		for _, forbidden := range []string{"sessionId", "safetySettings", "enumDescriptions", `"thought":true`, `"thoughtSignature"`} {
			if strings.Contains(openAIReq, forbidden) {
				t.Fatalf("upstream request leaked %s: %s", forbidden, openAIReq)
			}
		}
	})

	t.Run("openai streaming gzip", func(t *testing.T) {
		status, body, proto := send(t, payload("gemini-3.8-flash-medium", "read file"), true, true)
		if status != http.StatusOK || proto != "HTTP/2.0" {
			t.Fatalf("status=%d proto=%s body=%s", status, proto, body)
		}
		for _, want := range []string{`data: {"response":`, `"thought":true`, `"text":"hello"`, `"finishReason":"STOP"`, `"parts":[{"text":""}]`} {
			if !strings.Contains(body, want) {
				t.Fatalf("stream response missing %s: %s", want, body)
			}
		}
	})

	t.Run("openai tool call response strips synthetic id", func(t *testing.T) {
		status, body, _ := send(t, payload("gemini-3.8-flash-medium", "use-tool"), false, false)
		if status != http.StatusOK {
			t.Fatalf("status=%d body=%s", status, body)
		}
		if !strings.Contains(body, `"functionCall":{`) || strings.Contains(body, `"functionCall":{"id":`) {
			t.Fatalf("expected functionCall response without synthetic id: %s", body)
		}
	})

	t.Run("anthropic buffered", func(t *testing.T) {
		status, body, _ := send(t, payload("gemini-3.8-flash-high", "read file"), false, false)
		if status != http.StatusOK {
			t.Fatalf("status=%d body=%s", status, body)
		}
		for _, want := range []string{`"response"`, `"thought":true`, `"text":"plan"`, `"text":"hi"`, `"finishReason":"STOP"`} {
			if !strings.Contains(body, want) {
				t.Fatalf("response missing %s: %s", want, body)
			}
		}
		for _, want := range []string{`"type":"adaptive"`, `"display":"summarized"`, `"tool_use_id":"antigravity_call_read_file_0"`, `"effort":"high"`} {
			if !strings.Contains(anthropicReq, want) {
				t.Fatalf("anthropic request missing %s: %s", want, anthropicReq)
			}
		}
	})

	t.Run("anthropic streaming gzip", func(t *testing.T) {
		status, body, _ := send(t, payload("gemini-3.8-flash-high", "read file"), true, true)
		if status != http.StatusOK {
			t.Fatalf("status=%d body=%s", status, body)
		}
		for _, want := range []string{`data: {"response":`, `"thought":true`, `"text":"plan"`, `"text":"hello"`, `"finishReason":"STOP"`} {
			if !strings.Contains(body, want) {
				t.Fatalf("stream response missing %s: %s", want, body)
			}
		}
	})
}
