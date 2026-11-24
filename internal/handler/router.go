// Package handler assembles the gateway HTTP route tree from already-wired
// protocol handlers. It owns no business logic: readiness, auth scoping, and
// fallback policy live in the transport/usecase layers below it.
package handler

import (
	"net/http"

	"github.com/phongsathornpt/kokekokkor/pkg/middleware"
)

type Deps struct {
	GatewayAPIKey string
	Ready         func() bool
	OpenAI        http.Handler
	Anthropic     http.Handler
	Gemini        http.Handler
	OAuth         http.Handler
	Admin         http.Handler
	Auth          Authenticator
	Logger        Logger
}

func NewRouter(deps Deps) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health/live", func(w http.ResponseWriter, _ *http.Request) {
		writeHealth(w, http.StatusOK, "ok")
	})
	mux.HandleFunc("GET /health/ready", func(w http.ResponseWriter, _ *http.Request) {
		if deps.Ready != nil && !deps.Ready() {
			writeHealth(w, http.StatusServiceUnavailable, "not_ready")
			return
		}
		writeHealth(w, http.StatusOK, "ready")
	})
	if deps.OAuth != nil {
		mux.Handle("GET /oauth/{provider}/callback", deps.OAuth)
		if deps.Admin != nil {
			mux.Handle("GET /oauth/{provider}/start", redirectToAdminOAuthStart())
		}
	}
	if deps.Admin != nil {
		mux.Handle("/admin", deps.Admin)
		mux.Handle("/admin/", deps.Admin)
		mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/admin", http.StatusSeeOther)
		})
	}
	auth := deps.Auth
	if auth == nil {
		auth = StdAuthenticator{Key: deps.GatewayAPIKey}
	}
	mux.Handle("POST /v1/messages", auth.WrapAnthropic(deps.Anthropic))
	mux.Handle("POST /v1/messages/count_tokens", auth.WrapAnthropic(deps.Anthropic))
	mux.Handle("/v1beta/", auth.WrapGemini(deps.Gemini))
	mux.Handle("/v1beta", auth.WrapGemini(deps.Gemini))
	mux.Handle("/v1/", auth.WrapBearer(deps.OpenAI))
	mux.Handle("/v1", auth.WrapBearer(deps.OpenAI))
	handler := middleware.RequestID(mux)
	if deps.Logger != nil {
		handler = withAccessLog(deps.Logger, handler)
	}
	return handler
}
