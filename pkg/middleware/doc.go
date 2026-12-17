package middleware

// Middleware belongs below every layer: it wraps http.Handler values and may
// not reach into usecase, repository or handler, so it can never depend on
// business logic or persistence. Enforced by internal/archtest.TestFlatCleanArch.
