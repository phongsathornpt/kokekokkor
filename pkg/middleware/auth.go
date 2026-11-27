package middleware

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/phongsathornpt/kokekokkor/pkg/utils"
)

// authChallenge is the RFC 9110 §15.5.2 challenge sent with every 401. All
// three protocol middlewares accept an "Authorization: Bearer <key>" fallback,
// so one Bearer challenge covers each of them.
const authChallenge = `Bearer realm="kokekokkor"`

func BearerAuth(expected string, next http.Handler) http.Handler {
	if expected == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := utils.BearerToken(r.Header.Get("Authorization"))
		if !ok || !utils.APIKeyEqual(token, expected) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("WWW-Authenticate", authChallenge)
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{
					"message": "invalid API key",
					"type":    "authentication_error",
					"code":    "invalid_api_key",
				},
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func AnthropicKeyAuth(expected string, next http.Handler) http.Handler {
	if expected == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("X-Api-Key")
		if token == "" {
			if bearer, ok := utils.BearerToken(r.Header.Get("Authorization")); ok {
				token = bearer
			}
		}
		if !utils.APIKeyEqual(token, expected) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("WWW-Authenticate", authChallenge)
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": "error",
				"error": map[string]any{
					"type":    "authentication_error",
					"message": "invalid x-api-key",
				},
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func GeminiKeyAuth(expected string, next http.Handler) http.Handler {
	if expected == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("X-Goog-Api-Key")
		if token == "" {
			token = r.URL.Query().Get("key")
		}
		if token == "" {
			if bearer, ok := utils.BearerToken(strings.TrimSpace(r.Header.Get("Authorization"))); ok {
				token = bearer
			}
		}
		if !utils.APIKeyEqual(token, expected) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("WWW-Authenticate", authChallenge)
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{
					"code":    http.StatusUnauthorized,
					"message": "invalid x-goog-api-key",
					"status":  "UNAUTHENTICATED",
				},
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}
