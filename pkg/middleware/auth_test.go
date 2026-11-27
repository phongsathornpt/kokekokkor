package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/phongsathornpt/kokekokkor/pkg/middleware"
)

const expectedChallenge = `Bearer realm="kokekokkor"`

func TestAuthMiddlewareSendsChallengeOn401(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	cases := []struct {
		name     string
		wrap     func(http.Handler) http.Handler
		request  func(*http.Request)
		expected int
	}{
		{
			name: "bearer unauthorized",
			wrap: func(next http.Handler) http.Handler { return middleware.BearerAuth("expected", next) },
			request: func(*http.Request) {
			},
			expected: http.StatusUnauthorized,
		},
		{
			name: "bearer authorized",
			wrap: func(next http.Handler) http.Handler { return middleware.BearerAuth("expected", next) },
			request: func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer expected")
			},
			expected: http.StatusNoContent,
		},
		{
			name: "anthropic unauthorized",
			wrap: func(next http.Handler) http.Handler { return middleware.AnthropicKeyAuth("expected", next) },
			request: func(*http.Request) {
			},
			expected: http.StatusUnauthorized,
		},
		{
			name: "gemini unauthorized",
			wrap: func(next http.Handler) http.Handler { return middleware.GeminiKeyAuth("expected", next) },
			request: func(*http.Request) {
			},
			expected: http.StatusUnauthorized,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/v1/thing", nil)
			testCase.request(request)
			recorder := httptest.NewRecorder()
			testCase.wrap(next).ServeHTTP(recorder, request)

			if recorder.Code != testCase.expected {
				t.Fatalf("status = %d, want %d", recorder.Code, testCase.expected)
			}
			challenge := recorder.Header().Get("WWW-Authenticate")
			if testCase.expected == http.StatusUnauthorized {
				if challenge != expectedChallenge {
					t.Fatalf("WWW-Authenticate = %q, want %q", challenge, expectedChallenge)
				}
				return
			}
			if challenge != "" {
				t.Fatalf("WWW-Authenticate = %q on a successful request, want empty", challenge)
			}
		})
	}
}

func TestAuthMiddlewareDisabledWithoutKey(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	recorder := httptest.NewRecorder()
	middleware.BearerAuth("", next).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNoContent)
	}
}
