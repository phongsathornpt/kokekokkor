package middleware

import (
	"net/http"

	"github.com/phongsathornpt/kokekokkor/pkg/utils"
)

func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := utils.RequestID(r.Header.Get("X-Request-ID"))
		if id != "" {
			r.Header.Set("X-Request-ID", id)
			w.Header().Set("X-Request-ID", id)
		}
		next.ServeHTTP(w, r)
	})
}
