package handler

// mitm.passthrough.handler.go — Loop-safe HTTPS passthrough with custom DNS
// resolution (bypassing /etc/hosts) and Antigravity passthrough overrides.

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
)

const (
	dnsCacheTTL      = 5 * time.Minute
	maxDNSCacheItems = 1024
)

type cachedDNSAddr struct {
	ip        string
	expiresAt time.Time
}

// MITMPassthrough forwards non-intercepted MITM requests to the real upstream
// server by resolving hostnames via an external DNS server (bypassing /etc/hosts).
type MITMPassthrough struct {
	logger    *slog.Logger
	transport *http.Transport

	mu    sync.RWMutex
	cache map[string]cachedDNSAddr
}

// NewMITMPassthrough constructs a passthrough forwarder using upstreamDNS
// (e.g. "8.8.8.8:53") to bypass local hosts-file overrides.
func NewMITMPassthrough(logger *slog.Logger, upstreamDNS string) *MITMPassthrough {
	if strings.TrimSpace(upstreamDNS) == "" {
		upstreamDNS = "8.8.8.8:53"
	}
	p := &MITMPassthrough{
		logger: logger,
		cache:  make(map[string]cachedDNSAddr),
	}
	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			return d.DialContext(ctx, network, upstreamDNS)
		},
	}
	baseDialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	p.transport = &http.Transport{
		ForceAttemptHTTP2:      true,
		MaxIdleConns:           256,
		MaxIdleConnsPerHost:    64,
		IdleConnTimeout:        90 * time.Second,
		TLSHandshakeTimeout:    10 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return baseDialer.DialContext(ctx, network, addr)
			}
			ip, err := p.resolveHost(ctx, resolver, host)
			if err != nil {
				return nil, err
			}
			return baseDialer.DialContext(ctx, network, net.JoinHostPort(ip, port))
		},
	}
	return p
}

func (p *MITMPassthrough) resolveHost(ctx context.Context, resolver *net.Resolver, host string) (string, error) {
	if net.ParseIP(host) != nil {
		return host, nil
	}
	now := time.Now()
	p.mu.RLock()
	entry, ok := p.cache[host]
	p.mu.RUnlock()
	if ok && now.Before(entry.expiresAt) {
		return entry.ip, nil
	}

	addrs, err := resolver.LookupHost(ctx, host)
	if err != nil || len(addrs) == 0 {
		return "", err
	}
	ip := addrs[0]
	for _, candidate := range addrs {
		if parsed := net.ParseIP(candidate); parsed != nil && parsed.To4() != nil {
			ip = candidate
			break
		}
	}
	p.mu.Lock()
	if len(p.cache) >= maxDNSCacheItems {
		for k, v := range p.cache {
			if !now.Before(v.expiresAt) {
				delete(p.cache, k)
			}
		}
		if len(p.cache) >= maxDNSCacheItems {
			for k := range p.cache {
				delete(p.cache, k)
				break
			}
		}
	}
	p.cache[host] = cachedDNSAddr{ip: ip, expiresAt: now.Add(dnsCacheTTL)}
	p.mu.Unlock()
	return ip, nil
}

// ServeHTTP forwards the request with the given buffered body to the real upstream.
func (p *MITMPassthrough) ServeHTTP(w http.ResponseWriter, r *http.Request, body []byte) {
	rawHost := r.Host
	if rawHost == "" {
		rawHost = r.URL.Host
	}
	originalHost, port, err := net.SplitHostPort(rawHost)
	if err != nil {
		originalHost = rawHost
		port = ""
	}
	targetHost := domainmitm.PassthroughHostRewrite(originalHost, r.URL.Path)
	targetHostPort := targetHost
	if port != "" {
		targetHostPort = net.JoinHostPort(targetHost, port)
	}

	forwardBody := body
	userAgent := r.Header.Get("User-Agent")
	if tool, ok := domainmitm.ToolForHost(originalHost); ok && tool == domainmitm.ToolAntigravity {
		nextUA, nextBody, changed := domainmitm.ApplyAntigravityIDEVersionOverride(r.URL.Path, userAgent, body)
		if changed {
			userAgent = nextUA
			forwardBody = nextBody
		}
	}

	targetURL := *r.URL
	targetURL.Scheme = "https"
	targetURL.Host = targetHostPort

	var bodyReader io.Reader
	contentLength := int64(0)
	if forwardBody != nil {
		if len(forwardBody) > 0 {
			bodyReader = bytes.NewReader(forwardBody)
			contentLength = int64(len(forwardBody))
		}
	} else if r.Body != nil {
		// Stream non-buffered passthrough requests directly upstream.
		bodyReader = r.Body
		contentLength = r.ContentLength
	}
	outReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL.String(), bodyReader)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	outReq.Host = targetHost
	copyPassthroughHeaders(outReq.Header, r.Header)
	if userAgent != "" {
		outReq.Header.Set("User-Agent", userAgent)
	}
	if contentLength != 0 {
		outReq.ContentLength = contentLength
	}

	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		if p.logger != nil {
			p.logger.Warn("mitm passthrough error", "host", targetHost, "path", r.URL.Path, "error", err)
		}
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	copyPassthroughHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	streamCopy(w, resp.Body)
}

func copyPassthroughHeaders(dst, src http.Header) {
	for k, vals := range src {
		if isHopByHopHeader(k) {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func isHopByHopHeader(name string) bool {
	switch name {
	case "Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
		"Te", "Trailer", "Transfer-Encoding", "Upgrade", "Proxy-Connection":
		return true
	default:
		return false
	}
}

func streamCopy(w http.ResponseWriter, r io.Reader) {
	flusher, canFlush := w.(http.Flusher)
	isStream := strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") ||
		strings.Contains(w.Header().Get("Content-Type"), "eventstream")
	bufPtr := flushCopyBufferPool.Get().(*[]byte)
	defer flushCopyBufferPool.Put(bufPtr)
	buf := *bufPtr
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if canFlush && isStream {
				flusher.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}
