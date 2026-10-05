package anthropic

import (
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/transport/proxyforward"
)

func TestProxyBoundsResponseHeaders(t *testing.T) {
	proxy := New(slog.New(slog.NewTextHandler(io.Discard, nil)), "2023-06-01")
	transport, ok := proxy.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport = %T, want *http.Transport", proxy.Transport)
	}
	if transport.MaxResponseHeaderBytes != proxyforward.MaxResponseHeaderBytes {
		t.Fatalf("MaxResponseHeaderBytes = %d, want %d", transport.MaxResponseHeaderBytes, proxyforward.MaxResponseHeaderBytes)
	}
}
