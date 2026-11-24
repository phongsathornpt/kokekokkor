package handler

// health.handler.go groups the health/redirect edge endpoints:
// GET /health/live, GET /health/ready (router/server) + GET /oauth/{provider}/start redirect.
import (
	"net/http"
	"net/url"
)

// ---- from health.go ----
func RedirectToAdminOAuthStart() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/oauth/"+url.PathEscape(r.PathValue("provider"))+"/start", http.StatusSeeOther)
	})
}
