package middleware

import (
	"log/slog"
	"net/http"
	"sync"
	"time"
)

var accessLogWriterPool = sync.Pool{
	New: func() any { return new(accessLogResponseWriter) },
}

func Logging(logger *slog.Logger, next http.Handler) http.Handler {
	if logger == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		tracked := accessLogWriterPool.Get().(*accessLogResponseWriter)
		tracked.ResponseWriter = w
		tracked.status = 0
		tracked.bytes = 0
		defer func() {
			tracked.ResponseWriter = nil
			accessLogWriterPool.Put(tracked)
		}()
		next.ServeHTTP(tracked, r)
		status := tracked.status
		if status == 0 {
			status = http.StatusOK
		}
		logger.LogAttrs(r.Context(), slog.LevelInfo, "http request",
			slog.String("request_id", r.Header.Get("X-Request-ID")),
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", status),
			slog.Int64("bytes", tracked.bytes),
			slog.Duration("duration", time.Since(started)),
		)
	})
}
