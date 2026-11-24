package handler

import (
	"net/http"

	"github.com/phongsathornpt/kokekokkor/pkg/middleware"
)

// Authenticator scopes already-wired protocol handlers behind gateway auth.
type Authenticator interface {
	WrapBearer(http.Handler) http.Handler
	WrapAnthropic(http.Handler) http.Handler
	WrapGemini(http.Handler) http.Handler
}

// StdAuthenticator is the gateway-key authenticator used by the flat router.
type StdAuthenticator struct {
	Key string
}

func (a StdAuthenticator) WrapBearer(next http.Handler) http.Handler {
	return middleware.BearerAuth(a.Key, next)
}

func (a StdAuthenticator) WrapAnthropic(next http.Handler) http.Handler {
	return middleware.AnthropicKeyAuth(a.Key, next)
}

func (a StdAuthenticator) WrapGemini(next http.Handler) http.Handler {
	return middleware.GeminiKeyAuth(a.Key, next)
}
