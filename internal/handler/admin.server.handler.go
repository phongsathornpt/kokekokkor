package handler

import (
	"log/slog"
	"net/http"
	"time"
)

// Logger exposes structured logging to the flat handler layer.
type Logger interface {
	Slog() *slog.Logger
}

const maxRequestHeaderBytes = 64 << 10

// Server is the gateway HTTP listener. The route tree is built by
// internal/router (router.New) and passed in already wrapped with auth,
// request-correlation, and access-logging middleware; this type only owns
// listener-level timeouts and header bounds.
type Server struct {
	HTTP *http.Server
}

// NewServer wraps an already-built gateway handler in an http.Server. Route
// construction stays in internal/router so the route tree exists once.
func NewServer(addr string, handler http.Handler) *Server {
	return &Server{HTTP: &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    maxRequestHeaderBytes,
	}}
}
