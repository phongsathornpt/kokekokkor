package handler

// health.handler.go groups the health/redirect edge endpoints:
// GET /health/live, GET /health/ready, GET /health/version + GET /oauth/{provider}/start redirect.
import (
	"encoding/json"
	"net/http"
	"runtime"
	"runtime/debug"
)

// HealthVersion reports the binary's build version, Go toolchain version, and
// VCS commit metadata from runtime/debug.ReadBuildInfo.
func HealthVersion() http.HandlerFunc {
	type versionPayload struct {
		Version   string `json:"version"`
		GoVersion string `json:"go_version"`
		Commit    string `json:"commit,omitempty"`
		Modified  bool   `json:"modified,omitempty"`
	}
	payload := versionPayload{
		Version:   "devel",
		GoVersion: runtime.Version(),
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if info.Main.Version != "" {
			payload.Version = info.Main.Version
		}
		if info.GoVersion != "" {
			payload.GoVersion = info.GoVersion
		}
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				payload.Commit = setting.Value
			case "vcs.modified":
				payload.Modified = setting.Value == "true"
			}
		}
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
