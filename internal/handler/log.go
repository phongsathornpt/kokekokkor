package handler

import (
	"log/slog"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/pkg/middleware"
)

// Logger exposes structured logging to the flat handler layer.
type Logger interface {
	Slog() *slog.Logger
}

func withAccessLog(logger Logger, next http.Handler) http.Handler {
	if logger == nil {
		return next
	}
	return middleware.Logging(logger.Slog(), next)
}
