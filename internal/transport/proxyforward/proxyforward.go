// Package proxyforward consolidates the reverse-proxy machinery shared by the
// per-protocol upstream proxies: bounded response headers, per-base-URL proxy
// caching, bearer-token resolution, and retryable-status detection for route
// fallback.
package proxyforward

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/application/upstream"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

const MaxResponseHeaderBytes = 64 << 10

// BearerTokenResolver resolves OAuth access tokens for upstream providers.
type BearerTokenResolver interface {
	BearerToken(context.Context, string) (string, bool, error)
}

// CredentialApplier injects the resolved bearer token or the target API key
// into the cloned upstream request.
type CredentialApplier func(req *http.Request, bearerToken string, target provider.Target)

// Options configures a protocol-agnostic reverse proxy.
type Options struct {
	Logger          *slog.Logger
	Label           string
	StripHeaders    []string
	StripQueryKeys  []string
	DefaultHeaders  map[string]string
	ApplyCredential CredentialApplier
}

type Proxy struct {
	logger       *slog.Logger
	label        string
	stripHeaders []string
	stripQuery   []string
	defaults     map[string]string
	apply        CredentialApplier
	Transport    http.RoundTripper
	proxies      sync.Map
	bearerTokens BearerTokenResolver
}

// NewTransport returns the shared HTTP transport for upstream proxies and
// translation clients.
func NewTransport() http.RoundTripper {
	return &http.Transport{
		Proxy:                  http.ProxyFromEnvironment,
		ForceAttemptHTTP2:      true,
		MaxIdleConns:           256,
		MaxIdleConnsPerHost:    64,
		IdleConnTimeout:        90 * time.Second,
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  0,
		MaxResponseHeaderBytes: MaxResponseHeaderBytes,
	}
}

func New(opts Options, bearerTokens BearerTokenResolver) *Proxy {
	return &Proxy{
		logger:       opts.Logger,
		label:        opts.Label,
		stripHeaders: opts.StripHeaders,
		stripQuery:   opts.StripQueryKeys,
		defaults:     opts.DefaultHeaders,
		apply:        opts.ApplyCredential,
		Transport:    NewTransport(),
		bearerTokens: bearerTokens,
	}
}

func (p *Proxy) ServeHTTPTo(w http.ResponseWriter, r *http.Request, target provider.Target, allowFallback bool) error {
	upstreamURL, err := url.Parse(target.BaseURL)
	if err != nil {
		return fmt.Errorf("invalid %s upstream %q: %w", p.label, target.ID, err)
	}
	bearerToken, err := p.resolveBearerToken(r.Context(), target.ID)
	if err != nil {
		return err
	}

	base := p.reverseProxy(upstreamURL)
	proxy := *base
	var forwardErr error
	if allowFallback {
		proxy.ModifyResponse = func(response *http.Response) error {
			if upstream.RetryableStatus(response.StatusCode) {
				return retryableStatusError{label: p.label, statusCode: response.StatusCode}
			}
			return nil
		}
	}
	proxy.ErrorHandler = func(_ http.ResponseWriter, request *http.Request, err error) {
		forwardErr = err
		var retryable retryableStatusError
		reason := "transport_error"
		if errors.As(err, &retryable) {
			reason = "retryable_status"
		}
		p.logger.Warn(p.logPrefix()+"upstream attempt failed",
			"provider", target.ID,
			"upstream_model_fallback", allowFallback,
			"fallback_reason", reason,
			"request_id", request.Header.Get("X-Request-ID"),
			"upstream_status", retryable.statusCode,
			"error", err,
			"method", request.Method,
			"path", request.URL.Path,
		)
	}

	req := r.Clone(r.Context())
	req.Header = r.Header.Clone()
	for _, header := range p.stripHeaders {
		req.Header.Del(header)
	}
	for key, value := range p.defaults {
		if value == "" {
			continue
		}
		if req.Header.Get(key) == "" {
			req.Header.Set(key, value)
		}
	}
	if len(p.stripQuery) > 0 {
		query := req.URL.Query()
		stripped := false
		for _, key := range p.stripQuery {
			if query.Has(key) {
				query.Del(key)
				stripped = true
			}
		}
		if stripped {
			req.URL.RawQuery = query.Encode()
		}
	}
	p.apply(req, bearerToken, target)
	proxy.ServeHTTP(w, req)
	return forwardErr
}

func (p *Proxy) logPrefix() string {
	if p.label == "" {
		return ""
	}
	return p.label + " "
}

func (p *Proxy) resolveBearerToken(ctx context.Context, providerID string) (string, error) {
	if p.bearerTokens == nil {
		return "", nil
	}
	token, found, err := p.bearerTokens.BearerToken(ctx, providerID)
	if err != nil {
		return "", fmt.Errorf("resolve %s OAuth token: %w", p.label, err)
	}
	if !found {
		return "", nil
	}
	return token, nil
}

func (p *Proxy) reverseProxy(target *url.URL) *httputil.ReverseProxy {
	key := target.String()
	if cached, ok := p.proxies.Load(key); ok {
		return cached.(*httputil.ReverseProxy)
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) { pr.SetURL(target); pr.SetXForwarded() }, Transport: p.Transport, FlushInterval: -1}
	actual, _ := p.proxies.LoadOrStore(key, proxy)
	return actual.(*httputil.ReverseProxy)
}

type retryableStatusError struct {
	label      string
	statusCode int
}

func (e retryableStatusError) Error() string {
	if e.label == "" {
		return fmt.Sprintf("retryable upstream status %d", e.statusCode)
	}
	return fmt.Sprintf("retryable %s upstream status %d", e.label, e.statusCode)
}
