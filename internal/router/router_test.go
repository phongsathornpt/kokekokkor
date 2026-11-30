package router_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/handler"
	"github.com/phongsathornpt/kokekokkor/internal/router"
)

func testDeps(ready func() bool) router.Deps {
	// Every protocol route needs a non-nil handler because ServeMux rejects a
	// nil http.Handler; health tests never dispatch to them.
	stub := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotImplemented)
	})
	return router.Deps{
		Ready:     ready,
		OpenAI:    stub,
		Anthropic: stub,
		Gemini:    stub,
	}
}

func TestHealthResponsesAreNotCacheable(t *testing.T) {
	cases := []struct {
		name     string
		ready    func() bool
		expected int
		body     string
	}{
		{name: "ready", ready: func() bool { return true }, expected: http.StatusOK, body: `{"status":"ready"}`},
		{name: "not ready", ready: func() bool { return false }, expected: http.StatusServiceUnavailable, body: `{"status":"not_ready"}`},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			handler := router.New(testDeps(testCase.ready))
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/ready", nil))

			if recorder.Code != testCase.expected {
				t.Fatalf("status = %d, want %d", recorder.Code, testCase.expected)
			}
			if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want %q", got, "no-store")
			}
			if got := recorder.Body.String(); got != testCase.body {
				t.Fatalf("body = %q, want %q", got, testCase.body)
			}
		})
	}
}

func TestLivenessIsNotCacheable(t *testing.T) {
	handler := router.New(testDeps(func() bool { return false }))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/live", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want %q", got, "no-store")
	}
}

func TestVersionEndpoint(t *testing.T) {
	handler := router.New(testDeps(func() bool { return true }))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/version", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want %q", got, "no-store")
	}
	var payload map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if payload["version"] == "" || payload["go_version"] == "" {
		t.Fatalf("version payload missing fields: %v", payload)
	}
}

// TestAnthropicPathsDoNotBleedIntoOpenAIFacade guards a routing defect: with
// POST-qualified patterns, a GET to /v1/messages failed to match the Anthropic
// route and fell through to the method-agnostic /v1/ prefix, so the OpenAI
// facade answered it in the wrong vendor's error envelope.
func TestAnthropicPathsDoNotBleedIntoOpenAIFacade(t *testing.T) {
	reached := make(chan string, 4)
	mark := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			reached <- name
			w.WriteHeader(http.StatusOK)
		})
	}
	handler := router.New(router.Deps{
		Ready:     func() bool { return true },
		OpenAI:    mark("openai"),
		Anthropic: mark("anthropic"),
		Gemini:    mark("gemini"),
	})

	for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		t.Run("GET "+path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
			select {
			case name := <-reached:
				if name != "anthropic" {
					t.Fatalf("GET %s reached the %s handler, want the anthropic handler", path, name)
				}
			default:
				t.Fatalf("GET %s reached no handler, want the anthropic handler", path)
			}
			// The stub answers 200; what matters here is which facade claimed the
			// path. The 405 itself is asserted in test/e2e/urls_test.go against a
			// real Anthropic handler.
			if recorder.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want the stub's 200", path, recorder.Code)
			}
		})
	}
}

// TestAnthropicHandlerRejectsNonPost proves the handler itself owns the method
// check, so the 405 arrives even when the handler is reached directly rather
// than through the router.
func TestAnthropicHandlerRejectsNonPost(t *testing.T) {
	recorder := httptest.NewRecorder()
	(&handler.AnthropicHandler{}).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/messages", nil))

	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusMethodNotAllowed)
	}
	if got := recorder.Header().Get("Allow"); got != http.MethodPost {
		t.Fatalf("Allow = %q, want %q", got, http.MethodPost)
	}
	var envelope struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(recorder.Body).Decode(&envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if envelope.Type != "error" || envelope.Error.Type == "" {
		t.Fatalf("envelope = %+v, want an Anthropic error envelope", envelope)
	}
}
