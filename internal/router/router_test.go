package router_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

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
