package httpserver

import (
	"net/http"

	"github.com/phongsathornpt/kokekokkor/pkg/middleware"
)

func bearerAuth(expected string, next http.Handler) http.Handler {
	return middleware.BearerAuth(expected, next)
}

func anthropicAPIKeyAuth(expected string, next http.Handler) http.Handler {
	return middleware.AnthropicKeyAuth(expected, next)
}

func geminiAPIKeyAuth(expected string, next http.Handler) http.Handler {
	return middleware.GeminiKeyAuth(expected, next)
}

func apiKeyEqual(got, expected string) bool {
	return middleware.APIKeyEqual(got, expected)
}

func requestID(next http.Handler) http.Handler {
	return middleware.RequestID(next)
}
