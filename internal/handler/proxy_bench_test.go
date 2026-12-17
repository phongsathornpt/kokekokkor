package handler

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

type benchRoundTripper func(*http.Request) (*http.Response, error)

func (f benchRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func benchmarkProxy() *OpenAICompatProxy {
	proxy := NewOpenAICompatProxyWithBearerTokenResolver(
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		nil,
	)
	proxy.Transport = benchRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
		}
		const responseBody = `{"id":"chatcmpl-bench","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`
		return &http.Response{
			StatusCode:    http.StatusOK,
			Status:        "200 OK",
			Header:        http.Header{"Content-Type": {"application/json"}},
			Body:          io.NopCloser(strings.NewReader(responseBody)),
			ContentLength: int64(len(responseBody)),
			Request:       r,
		}, nil
	})
	return proxy
}

func benchmarkOpenAIBody(modelFirst bool, padBytes int) []byte {
	var body strings.Builder
	body.WriteString(`{"`)
	if modelFirst {
		body.WriteString(`model":"gpt-4o","messages":[{"role":"user","content":"`)
	} else {
		body.WriteString(`messages":[{"role":"user","content":"`)
	}
	body.WriteString(strings.Repeat("x", padBytes))
	if modelFirst {
		body.WriteString(`"}]}`)
	} else {
		body.WriteString(`"}],"model":"gpt-4o"}`)
	}
	return []byte(body.String())
}

type benchBody struct {
	data []byte
	at   int
}

func (r *benchBody) Read(p []byte) (int, error) {
	if r.at >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.at:])
	r.at += n
	return n, nil
}

func (r *benchBody) Close() error { return nil }

func BenchmarkPeekModel(b *testing.B) {
	cases := []struct {
		name string
		body []byte
	}{
		{"model-first", benchmarkOpenAIBody(true, 1024)},
		{"model-last-small", benchmarkOpenAIBody(false, 1024)},
		{"model-last-100kb", benchmarkOpenAIBody(false, 100*1024)},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			req.Header.Set("Content-Type", "application/json")
			body := make([]byte, 0)
			b.ReportAllocs()
			b.ResetTimer()
			req.ContentLength = int64(len(tc.body))
			for i := 0; i < b.N; i++ {
				req.Body = &benchBody{data: tc.body}
				if got := openaiRequestModel(req); got != "gpt-4o" {
					b.Fatalf("model = %q", got)
				}
				body = body[:0]
				if _, err := io.Copy(io.Discard, req.Body); err != nil {
					b.Fatal(err)
				}
			}
			_ = body
		})
	}
}

func BenchmarkProxyServeHTTPTo(b *testing.B) {
	proxy := benchmarkProxy()
	target := provider.Target{ID: "openai", Protocol: provider.ProtocolOpenAI, BaseURL: "http://upstream.test", APIKey: "secret"}
	body := benchmarkOpenAIBody(false, 1024)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer client")
		rec := httptest.NewRecorder()
		if err := proxy.ServeHTTPTo(rec, req, target, false); err != nil {
			b.Fatal(err)
		}
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d", rec.Code)
		}
	}
}
