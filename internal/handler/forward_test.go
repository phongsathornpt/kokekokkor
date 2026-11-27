package handler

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
	dst.Set("X-Request-ID", "gateway-own-id")
	CopyTranslatedHeaders(dst, src)

	for key, want := range map[string]string{
		"Content-Type":          "application/json",
		"Retry-After":           "30",
		"RateLimit-Remaining":   "42",
		"X-RateLimit-Reset":     "99",
		"X-Upstream-Request-ID": "req-123",
	} {
		if got := dst.Get(key); got != want {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
	// The gateway ID is authoritative for the client: the upstream value must
	// not overwrite it and must not be appended as a second value.
	if got := dst.Values("X-Request-ID"); len(got) != 1 || got[0] != "gateway-own-id" {
		t.Fatalf("X-Request-ID = %v, want [gateway-own-id]", got)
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
	if got := dst.Get("X-Upstream-Request-ID"); got != "req-456" {
		t.Fatalf("X-Upstream-Request-ID = %q, want req-456", got)
	}
	if got := dst.Get("X-Request-ID"); got != "" {
		t.Fatalf("upstream X-Request-ID leaked onto the client header: %q", got)
	}
}

func TestUpstreamHeaderRewriterMovesRequestID(t *testing.T) {
	response := &http.Response{Header: http.Header{}}
	response.Header.Set("X-Request-ID", "upstream-id")
	response.Header.Set("Content-Type", "application/json")
	if err := upstreamHeaderRewriter(response); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	if got := response.Header.Values("X-Request-ID"); len(got) != 0 {
		t.Fatalf("X-Request-ID still present: %v", got)
	}
	if got := response.Header.Get("X-Upstream-Request-ID"); got != "upstream-id" {
		t.Fatalf("X-Upstream-Request-ID = %q, want upstream-id", got)
	}
	if got := response.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("unrelated header dropped: %q", got)
	}
}
