// Package router is the flat clean-architecture entrypoint: it owns only the
// gateway HTTP route tree. Business logic stays in handler/usecase code;
// persistence contracts stay in repository.
package router

import (
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/handler"
	"github.com/phongsathornpt/kokekokkor/pkg/middleware"
)

// Deps wires already-built protocol/admin/oauth handlers behind route
// patterns and auth/middleware scopes.
type Deps struct {
	GatewayAPIKey string
	Ready         func() bool
	OpenAI        http.Handler
	Anthropic     http.Handler
	Gemini        http.Handler
	OAuth         http.Handler
	Admin         http.Handler
	Auth          handler.Authenticator
	Logger        handler.Logger
}

// New builds the gateway route tree.
func New(deps Deps) http.Handler {
	mux := http.NewServeMux()
	// Health answers are never cacheable: a shared cache must not keep serving
	// "ready" after the instance has gone unready.
	mux.HandleFunc("GET /health/live", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("GET /health/ready", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if deps.Ready != nil && !deps.Ready() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"not_ready"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ready"}`))
	})
	mux.HandleFunc("GET /health/version", handler.HealthVersion())
	if deps.OAuth != nil {
		mux.Handle("GET /oauth/{provider}/callback", deps.OAuth)
		if deps.Admin != nil {
			mux.Handle("GET /oauth/{provider}/start", handler.RedirectToAdminOAuthStart())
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
		auth = handler.StdAuthenticator{Key: deps.GatewayAPIKey}
	}
	// /v1/messages and /v1/messages/count_tokens are registered without a
	// method qualifier on purpose. With a POST-only pattern, a GET falls
	// through to the method-agnostic /v1/ prefix and gets answered by the
	// OpenAI facade in the wrong envelope. Claiming the paths here lets the
	// Anthropic handler own every method and answer 405 itself.
	mux.Handle("/v1/messages/count_tokens", auth.WrapAnthropic(deps.Anthropic))
	mux.Handle("/v1/messages", auth.WrapAnthropic(deps.Anthropic))
	mux.Handle("/v1beta/", auth.WrapGemini(deps.Gemini))
	mux.Handle("/v1beta", auth.WrapGemini(deps.Gemini))
	mux.Handle("/v1/", auth.WrapBearer(deps.OpenAI))
	mux.Handle("/v1", auth.WrapBearer(deps.OpenAI))
	assembled := middleware.RequestID(mux)
	if deps.Logger != nil {
		assembled = middleware.Logging(deps.Logger.Slog(), assembled)
	}
	return assembled
}
