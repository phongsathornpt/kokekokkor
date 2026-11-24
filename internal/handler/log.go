package handler

import "log/slog"

// Logger exposes structured logging to the flat handler layer.
type Logger interface {
	Slog() *slog.Logger
}
