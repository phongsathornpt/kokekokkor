package handler

import (
	"context"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/web"
)

func writeMutationSuccess(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = web.MutationSuccess(message).Render(context.Background(), w)
}

func mutationOK(w http.ResponseWriter) {
	w.Header().Set("HX-Refresh", "true")
	w.WriteHeader(http.StatusNoContent)
}

// created answers a resource-creating mutation. htmx gets the 204 + HX-Refresh
// encoding it needs (204 is in htmx's noSwap list, so HX-Refresh drives the
// reload); a client that is not htmx gets the RFC 9110 answer for a create so
// this is distinguishable from an idempotent update.
func created(w http.ResponseWriter, r *http.Request, location string) {
	if r.Header.Get("HX-Request") != "" {
		mutationOK(w)
		return
	}
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusCreated)
}

func writeMutationError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = web.MutationError(code, message).Render(context.Background(), w)
}
