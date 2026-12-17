package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type tokenResolverFunc func(context.Context, string) (string, bool, error)

func (f tokenResolverFunc) BearerToken(ctx context.Context, providerID string) (string, bool, error) {
	return f(ctx, providerID)
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func proxyResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    nil,
	}
}

type closeTrackingReadCloser struct {
	reader io.Reader
	closed bool
}

func (r *closeTrackingReadCloser) Read(p []byte) (int, error) { return r.reader.Read(p) }
func (r *closeTrackingReadCloser) Close() error {
	r.closed = true
	return nil
}

type trackingResponseWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newTrackingResponseWriter() *trackingResponseWriter {
	return &trackingResponseWriter{header: http.Header{}}
}

func (w *trackingResponseWriter) Header() http.Header { return w.header }
func (w *trackingResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *trackingResponseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}

func TestProxyStripsAndRewritesProtocolHeadersQueries(t *testing.T) {
	cases := []struct {
		name       string
		newProxy   func() *Proxy
		requestURL string
		headers    map[string]string
		target     provider.Target
		wantHeader map[string]string
		absent     []string
		wantQuery  string
		wantPath   string
	}{
		{
			name: "openai",
			newProxy: func() *Proxy {
				p := NewOpenAICompatProxyWithBearerTokenResolver(testLogger(), nil)
				return &p.Proxy
			},
			requestURL: "http://gateway.test/v1/chat/completions?foo=bar",
			headers: map[string]string{
				"Authorization": "Bearer client-key",
				"X-Custom":      "kept",
			},
			target:     provider.Target{ID: "openai", Protocol: provider.ProtocolOpenAI, BaseURL: "http://upstream.test/base", APIKey: "upstream-key"},
			wantHeader: map[string]string{"Authorization": "Bearer upstream-key", "X-Custom": "kept", "X-Forwarded-Host": "gateway.test", "X-Forwarded-Proto": "http"},
			wantQuery:  "foo=bar",
			wantPath:   "/base/v1/chat/completions",
		},
		{
			name: "anthropic default version",
			newProxy: func() *Proxy {
				p := NewAnthropicProxyWithBearerTokenResolver(testLogger(), "2023-06-01", nil)
				return &p.Proxy
			},
			requestURL: "http://gateway.test/v1/messages",
			headers: map[string]string{
				"Authorization": "Bearer client-key",
				"X-Api-Key":     "client-anthropic-key",
			},
			target:     provider.Target{ID: "anthropic", Protocol: provider.ProtocolAnthropic, BaseURL: "http://upstream.test", APIKey: "upstream-anthropic-key"},
			wantHeader: map[string]string{"X-Api-Key": "upstream-anthropic-key", "Anthropic-Version": "2023-06-01"},
			absent:     []string{"Authorization"},
			wantPath:   "/v1/messages",
		},
		{
			name: "gemini strips key query and headers",
			newProxy: func() *Proxy {
				p := NewGeminiProxyWithBearerTokenResolver(testLogger(), nil)
				return &p.Proxy
			},
			requestURL: "http://gateway.test/v1beta/models/gemini-2.5:generateContent?alt=sse&key=client-key&x=1",
			headers: map[string]string{
				"Authorization":   "Bearer client-key",
				"X-Goog-Api-Key":  "client-gemini-key",
				"X-Forwarded-For": "spoofed",
			},
			target:     provider.Target{ID: "gemini", Protocol: provider.ProtocolGemini, BaseURL: "http://upstream.test", APIKey: "upstream-gemini-key"},
			wantHeader: map[string]string{"X-Goog-Api-Key": "upstream-gemini-key", "X-Forwarded-For": "192.0.2.1"},
			absent:     []string{"Authorization"},
			wantQuery:  "alt=sse&x=1",
			wantPath:   "/v1beta/models/gemini-2.5:generateContent",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var captured *http.Request
			var capturedBody []byte
			proxy := tc.newProxy()
			proxy.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				captured = r
				if r.Body != nil {
					capturedBody, _ = io.ReadAll(r.Body)
				}
				return proxyResponse(http.StatusOK, `{"ok":true}`), nil
			})

			req := httptest.NewRequest(http.MethodPost, tc.requestURL, strings.NewReader(`{"model":"m"}`))
			req.RemoteAddr = "192.0.2.1:1234"
			for key, value := range tc.headers {
				req.Header.Set(key, value)
			}
			originalHeader := req.Header.Clone()
			originalRawQuery := req.URL.RawQuery
			recorder := httptest.NewRecorder()
			if err := proxy.ServeHTTPTo(recorder, req, tc.target, false); err != nil {
				t.Fatalf("ServeHTTPTo() error = %v", err)
			}
			if captured == nil {
				t.Fatal("upstream transport was not called")
			}
			if captured.URL.Scheme != "http" || captured.URL.Host != "upstream.test" || captured.URL.Path != tc.wantPath {
				t.Fatalf("upstream URL = %s://%s%s", captured.URL.Scheme, captured.URL.Host, captured.URL.Path)
			}
			if captured.URL.RawQuery != tc.wantQuery {
				t.Fatalf("RawQuery = %q, want %q", captured.URL.RawQuery, tc.wantQuery)
			}
			for key, want := range tc.wantHeader {
				if got := captured.Header.Get(key); got != want {
					t.Fatalf("upstream %s = %q, want %q", key, got, want)
				}
			}
			for _, key := range tc.absent {
				if got := captured.Header.Get(key); got != "" {
					t.Fatalf("upstream %s leaked: %q", key, got)
				}
			}
			if got := captured.Header.Get("X-Forwarded-Host"); got == "" {
				t.Fatal("X-Forwarded-Host missing")
			}
			if got := captured.Header.Get("X-Forwarded-Proto"); got == "" {
				t.Fatal("X-Forwarded-Proto missing")
			}
			if string(capturedBody) != `{"model":"m"}` {
				t.Fatalf("upstream body = %q", capturedBody)
			}

			// The inbound request must stay untouched so a fallback attempt can
			// clone and retry it.
			if req.URL.RawQuery != originalRawQuery || req.URL.Path != strings.TrimPrefix(strings.SplitN(tc.requestURL, "?", 2)[0], "http://gateway.test") {
				t.Fatalf("inbound URL mutated: %q", req.URL.String())
			}
			for key := range originalHeader {
				if got := req.Header.Values(key); len(got) != len(originalHeader[key]) {
					t.Fatalf("inbound header %s mutated: %v", key, got)
				}
			}
			if got := req.Header.Get("Authorization"); got != tc.headers["Authorization"] {
				t.Fatalf("inbound Authorization mutated: %q", got)
			}
			if recorder.Code != http.StatusOK || recorder.Body.String() != `{"ok":true}` {
				t.Fatalf("response = %d %q", recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestProxyUsesResolvedBearerTokenPerRequest(t *testing.T) {
	var gotAuth string
	proxy := NewOpenAICompatProxyWithBearerTokenResolver(testLogger(), tokenResolverFunc(func(_ context.Context, providerID string) (string, bool, error) {
		return "oauth-" + providerID, true, nil
	}))
	proxy.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotAuth = r.Header.Get("Authorization")
		return proxyResponse(http.StatusOK, `{}`), nil
	})
	req := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/chat/completions", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer client")
	recorder := httptest.NewRecorder()
	target := provider.Target{ID: "openai", Protocol: provider.ProtocolOpenAI, BaseURL: "http://upstream.test", APIKey: "api-key"}
	if err := proxy.ServeHTTPTo(recorder, req, target, false); err != nil {
		t.Fatalf("ServeHTTPTo() error = %v", err)
	}
	if gotAuth != "Bearer oauth-openai" {
		t.Fatalf("Authorization = %q, want resolved OAuth token", gotAuth)
	}
}

func TestProxyFallbackStatusPolicy(t *testing.T) {
	retryableStatuses := []int{429, 500, 502, 503, 504, 529}
	for _, status := range retryableStatuses {
		t.Run(fmt.Sprintf("retryable %d", status), func(t *testing.T) {
			body := &closeTrackingReadCloser{reader: strings.NewReader("upstream failure")}
			proxy := NewOpenAICompatProxyWithBearerTokenResolver(testLogger(), nil)
			proxy.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				response := proxyResponse(status, "")
				response.Body = body
				return response, nil
			})
			writer := newTrackingResponseWriter()
			req := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/chat/completions", strings.NewReader(`{}`))
			err := proxy.ServeHTTPTo(writer, req, provider.Target{ID: "openai", Protocol: provider.ProtocolOpenAI, BaseURL: "http://upstream.test"}, true)
			var retryable retryableStatusError
			if !errors.As(err, &retryable) || retryable.statusCode != status {
				t.Fatalf("ServeHTTPTo() error = %v, want retryable %d", err, status)
			}
			if writer.status != 0 || writer.body.Len() != 0 || len(writer.header) != 0 {
				t.Fatalf("retryable response was committed: status=%d headers=%v body=%q", writer.status, writer.header, writer.body.String())
			}
			if !body.closed {
				t.Fatal("retryable upstream response body was not closed")
			}
		})
	}

	t.Run("retryable status committed when fallback disabled", func(t *testing.T) {
		proxy := NewOpenAICompatProxyWithBearerTokenResolver(testLogger(), nil)
		proxy.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return proxyResponse(http.StatusServiceUnavailable, `{"error":{"message":"busy"}}`), nil
		})
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/chat/completions", strings.NewReader(`{}`))
		err := proxy.ServeHTTPTo(recorder, req, provider.Target{ID: "openai", Protocol: provider.ProtocolOpenAI, BaseURL: "http://upstream.test"}, false)
		if err != nil {
			t.Fatalf("ServeHTTPTo() error = %v", err)
		}
		if recorder.Code != http.StatusServiceUnavailable || recorder.Body.String() != `{"error":{"message":"busy"}}` {
			t.Fatalf("response = %d %q", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("non-retryable status committed", func(t *testing.T) {
		proxy := NewOpenAICompatProxyWithBearerTokenResolver(testLogger(), nil)
		proxy.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return proxyResponse(http.StatusBadRequest, `{"error":{"message":"bad"}}`), nil
		})
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/chat/completions", strings.NewReader(`{}`))
		err := proxy.ServeHTTPTo(recorder, req, provider.Target{ID: "openai", Protocol: provider.ProtocolOpenAI, BaseURL: "http://upstream.test"}, true)
		if err != nil {
			t.Fatalf("ServeHTTPTo() error = %v", err)
		}
		if recorder.Code != http.StatusBadRequest || recorder.Body.String() != `{"error":{"message":"bad"}}` {
			t.Fatalf("response = %d %q", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("transport error is pre-commit", func(t *testing.T) {
		transportErr := errors.New("dial failed")
		proxy := NewOpenAICompatProxyWithBearerTokenResolver(testLogger(), nil)
		proxy.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, transportErr
		})
		writer := newTrackingResponseWriter()
		req := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/chat/completions", strings.NewReader(`{}`))
		err := proxy.ServeHTTPTo(writer, req, provider.Target{ID: "openai", Protocol: provider.ProtocolOpenAI, BaseURL: "http://upstream.test"}, true)
		if !errors.Is(err, transportErr) {
			t.Fatalf("ServeHTTPTo() error = %v, want %v", err, transportErr)
		}
		if writer.status != 0 || writer.body.Len() != 0 || len(writer.header) != 0 {
			t.Fatalf("transport error committed a response: status=%d headers=%v body=%q", writer.status, writer.header, writer.body.String())
		}
	})
}

func TestProxySharedCacheConcurrentRequestState(t *testing.T) {
	proxy := NewOpenAICompatProxyWithBearerTokenResolver(testLogger(), nil)
	proxy.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		return proxyResponse(http.StatusOK, fmt.Sprintf("%s|%s|%s", r.Header.Get("Authorization"), r.URL.RawQuery, body)), nil
	})
	const baseURL = "http://shared-upstream.test"
	targets := []provider.Target{
		{ID: "a", Protocol: provider.ProtocolOpenAI, BaseURL: baseURL, APIKey: "key-a"},
		{ID: "b", Protocol: provider.ProtocolOpenAI, BaseURL: baseURL, APIKey: "key-b"},
	}

	const workers = 16
	const iterations = 25
	var wg sync.WaitGroup
	errs := make(chan error, workers*iterations)
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				target := targets[(worker+i)%len(targets)]
				body := fmt.Sprintf("body-%d-%d", worker, i)
				query := fmt.Sprintf("worker=%d&i=%d", worker, i)
				req := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/chat/completions?"+query, strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer client")
				recorder := httptest.NewRecorder()
				if err := proxy.ServeHTTPTo(recorder, req, target, false); err != nil {
					errs <- err
					continue
				}
				got := recorder.Body.String()
				want := fmt.Sprintf("Bearer %s|%s|%s", target.APIKey, query, body)
				if got != want {
					errs <- fmt.Errorf("worker %d iter %d: got %q, want %q", worker, i, got, want)
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestCloneWithBodyDoesNotMutateOriginal(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("original"))
	req.Header.Set("Authorization", "Bearer client")
	req.Header.Set("Content-Length", "8")

	clone := CloneWithBody(req, []byte("rewritten"))
	if clone == req {
		t.Fatal("CloneWithBody returned the original request")
	}
	if got := clone.Header.Get("Content-Length"); got != "" {
		t.Fatalf("clone Content-Length = %q, want empty", got)
	}
	if got := req.Header.Get("Content-Length"); got != "8" {
		t.Fatalf("original Content-Length = %q, want 8", got)
	}
	clone.Header.Set("Authorization", "Bearer changed")
	if got := req.Header.Get("Authorization"); got != "Bearer client" {
		t.Fatalf("original Authorization = %q, want Bearer client", got)
	}
	cloneBody, err := io.ReadAll(clone.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(cloneBody) != "rewritten" {
		t.Fatalf("clone body = %q", cloneBody)
	}
	originalBody, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(originalBody) != "original" {
		t.Fatalf("original body = %q", originalBody)
	}
}

func TestFlushCopyStreamsAndPropagatesErrors(t *testing.T) {
	payload := bytes.Repeat([]byte("stream-data-"), 4096)
	recorder := httptest.NewRecorder()
	if err := FlushCopy(recorder, bytes.NewReader(payload)); err != nil {
		t.Fatalf("FlushCopy() error = %v", err)
	}
	if !bytes.Equal(recorder.Body.Bytes(), payload) {
		t.Fatalf("FlushCopy wrote %d bytes, want %d", recorder.Body.Len(), len(payload))
	}
	if !recorder.Flushed {
		t.Fatal("FlushCopy did not flush the response writer")
	}

	readErr := errors.New("stream read failed")
	recorder = httptest.NewRecorder()
	err := FlushCopy(recorder, io.MultiReader(strings.NewReader("partial"), errorReader{err: readErr}))
	if !errors.Is(err, readErr) {
		t.Fatalf("FlushCopy() error = %v, want %v", err, readErr)
	}
	if recorder.Body.String() != "partial" {
		t.Fatalf("partial body = %q", recorder.Body.String())
	}
}

type errorReader struct{ err error }

func (r errorReader) Read([]byte) (int, error) { return 0, r.err }

func TestOpenAINativeFallbackRewritesModelWithFreshBody(t *testing.T) {
	const (
		aliasModel    = "alias-model"
		primaryModel  = "primary-upstream-model"
		backupModel   = "backup-upstream-model"
		primarySecret = "primary-secret"
		backupSecret  = "backup-secret"
	)
	type capturedAttempt struct {
		host   string
		auth   string
		model  string
		bodyOK bool
	}
	var (
		mu       sync.Mutex
		captured []capturedAttempt
	)
	proxy := NewOpenAICompatProxyWithBearerTokenResolver(testLogger(), nil)
	proxy.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rawBody, _ := io.ReadAll(r.Body)
		var payload struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		decodeErr := json.Unmarshal(rawBody, &payload)
		attempt := capturedAttempt{
			host:   r.URL.Host,
			auth:   r.Header.Get("Authorization"),
			model:  payload.Model,
			bodyOK: decodeErr == nil && len(payload.Messages) == 1 && payload.Messages[0].Content == "hello",
		}
		mu.Lock()
		captured = append(captured, attempt)
		mu.Unlock()
		if r.URL.Host == "primary.test" {
			return proxyResponse(http.StatusServiceUnavailable, `{"error":{"message":"overloaded"}}`), nil
		}
		return proxyResponse(http.StatusOK, `{"id":"ok"}`), nil
	})

	targets := []provider.Target{
		{ID: "primary", Protocol: provider.ProtocolOpenAI, BaseURL: "http://primary.test", APIKey: primarySecret},
		{ID: "backup", Protocol: provider.ProtocolOpenAI, BaseURL: "http://backup.test", APIKey: backupSecret},
	}
	router, err := provider.NewProtocolTable(targets, nil, map[string][]provider.RouteTarget{
		aliasModel: {
			{ProviderID: "primary", Model: primaryModel},
			{ProviderID: "backup", Model: backupModel},
		},
	})
	if err != nil {
		t.Fatalf("NewProtocolTable() error = %v", err)
	}
	h := NewOpenAIHandler(router, proxy, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"alias-model","messages":[{"role":"user","content":"hello"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK || recorder.Body.String() != `{"id":"ok"}` {
		t.Fatalf("response = %d %q", recorder.Code, recorder.Body.String())
	}
	if len(captured) != 2 {
		t.Fatalf("upstream attempts = %d, want 2: %#v", len(captured), captured)
	}
	if captured[0].host != "primary.test" || captured[0].auth != "Bearer "+primarySecret || captured[0].model != primaryModel || !captured[0].bodyOK {
		t.Fatalf("primary attempt = %#v", captured[0])
	}
	if captured[1].host != "backup.test" || captured[1].auth != "Bearer "+backupSecret || captured[1].model != backupModel || !captured[1].bodyOK {
		t.Fatalf("backup attempt = %#v", captured[1])
	}
}

func TestNewTransportDisablesAutomaticCompression(t *testing.T) {
	transport, ok := NewTransport().(*http.Transport)
	if !ok {
		t.Fatal("NewTransport() did not return *http.Transport")
	}
	if !transport.DisableCompression {
		t.Fatal("NewTransport().DisableCompression = false, want true")
	}
}
