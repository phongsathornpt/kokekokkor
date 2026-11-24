package handler

import (
	"encoding/json"
	"net/http"
	"net/url"
)

func writeHealth(w http.ResponseWriter, status int, state string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": state})
}

func redirectToAdminOAuthStart() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/oauth/"+url.PathEscape(r.PathValue("provider"))+"/start", http.StatusSeeOther)
	})
}
