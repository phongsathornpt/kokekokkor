package handler

// health.handler.go groups the health/redirect edge endpoints:
// GET /health/live, GET /health/ready, GET /health/version + GET /oauth/{provider}/start redirect.
import (
	"encoding/json"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/version"
)

// HealthVersion reports the binary's build version, Go toolchain version, and
// VCS commit metadata resolved from link-time values and build info.
func HealthVersion() http.HandlerFunc {
	type versionPayload struct {
		Version   string `json:"version"`
		GoVersion string `json:"go_version"`
		Commit    string `json:"commit,omitempty"`
		Modified  bool   `json:"modified,omitempty"`
	}
	info := version.Get()
	payload := versionPayload{
		Version:   info.Version,
		GoVersion: info.GoVersion,
		Commit:    info.Commit,
		Modified:  info.Modified,
	}
	body, _ := json.Marshal(payload)
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}
}

func RedirectToAdminOAuthStart() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin#providers", http.StatusSeeOther)
	})
}
