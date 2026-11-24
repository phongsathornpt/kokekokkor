package handler

import "net/http"

// AdminHandler is the already-wired HTMX admin dashboard surface.
type AdminHandler struct {
	Handler http.Handler
}

// OAuthHandler is the already-wired OAuth callback handler surface.
type OAuthHandler struct {
	Handler http.Handler
}
