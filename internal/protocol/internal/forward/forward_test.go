package forward

import (
	"net/http"
	"testing"
)

func TestCopyTranslatedHeadersPreservesCorrelationAndRateLimit(t *testing.T) {
	src := http.Header{}
	src.Set("Content-Type", "application/json")
	src.Set("X-Request-ID", "req-123")
	src.Set("Retry-After", "30")
	src.Set("RateLimit-Remaining", "42")
	src.Set("X-RateLimit-Reset", "99")
	src.Set("Authorization", "Bearer secret")
	src.Set("Set-Cookie", "session=abc")

	dst := http.Header{}
	CopyTranslatedHeaders(dst, src)

	for key, want := range map[string]string{
		"Content-Type":        "application/json",
		"X-Request-ID":        "req-123",
		"Retry-After":         "30",
		"RateLimit-Remaining": "42",
		"X-RateLimit-Reset":   "99",
	} {
		if got := dst.Get(key); got != want {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
	if got := dst.Get("Authorization"); got != "" {
		t.Fatalf("Authorization leaked: %q", got)
	}
	if got := dst.Get("Set-Cookie"); got != "" {
		t.Fatalf("Set-Cookie leaked: %q", got)
	}
}

func TestCopyRetryAfterPreservesRequestID(t *testing.T) {
	src := http.Header{}
	src.Set("Retry-After", "5")
	src.Set("X-Request-ID", "req-456")
	dst := http.Header{}
	CopyRetryAfter(dst, src)
	if got := dst.Get("Retry-After"); got != "5" {
		t.Fatalf("Retry-After = %q, want 5", got)
	}
	if got := dst.Get("X-Request-ID"); got != "req-456" {
		t.Fatalf("X-Request-ID = %q, want req-456", got)
	}
}
