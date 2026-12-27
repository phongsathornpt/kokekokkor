package handler

// routing.handler.go — Route table, upstream envelope, shared forward helpers.
import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/translate"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
)

// Package forward consolidates the request-replay, header, and translated
// response helpers shared by the OpenAI, Anthropic, and Gemini protocol
// handlers, so fallback and response-writing behavior cannot drift between
// them.
const (
	MaxReplayBodyBytes            = 64 << 20
	MaxTranslatedStreamErrorBytes = 1 << 20
)

var ErrReplayBodyTooLarge = errors.New("request body exceeds replay limit")

// Forwarder dispatches a request to a routed upstream target.
type Forwarder interface {
	// ServeHTTPTo returns an error only when no upstream response has been
	// committed to w. When allowFallback is true, retryable upstream statuses
	// may also be returned as errors before their headers/body are written.
	ServeHTTPTo(http.ResponseWriter, *http.Request, provider.Target, bool) error
}

// ErrorCodes maps translated-response failures onto the error vocabulary of
// the client-facing protocol. Label names the upstream protocol in
// retryable-status messages. ForceSSEHeaders makes translated streams always
// emit text/event-stream and Cache-Control: no-cache instead of copying the
// upstream Content-Type.
type ErrorCodes struct {
	Response        string
	Request         string
	Unsupported     string
	Upstream        string
	Label           string
	ForceSSEHeaders bool
}

// ErrorWriter writes a protocol-specific error response.
type ErrorWriter func(w http.ResponseWriter, status int, code, message string)

func ReplayBody(r *http.Request) ([]byte, error) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, nil
	}

	limited := io.LimitReader(r.Body, MaxReplayBodyBytes+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("read request body: %w", err)
	}
	if len(body) > MaxReplayBodyBytes {
		return nil, ErrReplayBodyTooLarge
	}
	return body, nil
}

func RewriteTopLevelModel(body []byte, model string) ([]byte, error) {
	// Fast path: splice the top-level "model" string value in place. This
	// avoids a full Unmarshal-to-map plus Marshal round trip (O(n) decode +
	// O(n) encode with key sorting and re-escaping) on every fallback
	// attempt. Falls back to the map rewrite only when the value is not a
	// plain JSON string or the shape is unexpected.
	if spliced, ok := spliceTopLevelModelString(body, model); ok {
		return spliced, nil
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode request JSON for model rewrite: %w", err)
	}
	if _, ok := payload["model"]; !ok {
		return nil, errors.New("request JSON has no top-level model field")
	}

	encodedModel, err := json.Marshal(model)
	if err != nil {
		return nil, fmt.Errorf("encode upstream model: %w", err)
	}
	payload["model"] = encodedModel

	rewritten, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode rewritten request JSON: %w", err)
	}
	return rewritten, nil
}

// spliceTopLevelModelString replaces the first top-level "model": "<value>"
// pair with the JSON-encoded model, preserving the rest of the body
// byte-for-byte. It reports false when the body is not shaped as expected
// so the caller can use the generic map rewrite.
func spliceTopLevelModelString(body []byte, model string) ([]byte, bool) {
	depth := 0
	inString := false
	escaped := false
	for i := 0; i < len(body); i++ {
		c := body[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			// Possible key at depth 1: try to match `"model"` followed by `:`.
			if depth == 1 && matchModelKey(body, i) {
				end := skipWhitespace(body, matchEnd(body, i))
				if end >= len(body) || body[end] != ':' {
					return nil, false
				}
				start := skipWhitespace(body, end+1)
				if start >= len(body) || body[start] != '"' {
					return nil, false
				}
				valueEnd := scanJSONStringEnd(body, start)
				if valueEnd < 0 {
					return nil, false
				}
				encoded, err := json.Marshal(model)
				if err != nil {
					return nil, false
				}
				out := make([]byte, 0, len(body)-(valueEnd-start)+len(encoded))
				out = append(out, body[:start]...)
				out = append(out, encoded...)
				out = append(out, body[valueEnd:]...)
				return out, true
			}
			inString = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth < 0 {
				return nil, false
			}
		}
	}
	return nil, false
}

func matchModelKey(body []byte, at int) bool {
	const key = `"model"`
	if at+len(key) > len(body) {
		return false
	}
	for i := 0; i < len(key); i++ {
		if body[at+i] != key[i] {
			return false
		}
	}
	return true
}

func matchEnd(body []byte, at int) int { return at + len(`"model"`) }

func skipWhitespace(body []byte, at int) int {
	for at < len(body) {
		switch body[at] {
		case ' ', '\t', '\n', '\r':
			at++
		default:
			return at
		}
	}
	return at
}

// scanJSONStringEnd returns the index just past the closing quote of the
// JSON string starting at body[start] (which must be `"`), or -1.
func scanJSONStringEnd(body []byte, start int) int {
	escaped := false
	for i := start + 1; i < len(body); i++ {
		c := body[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == '"' {
			return i + 1
		}
	}
	return -1
}

func CloneWithBody(r *http.Request, body []byte) *http.Request {
	// Request.Clone already deep-copies Header, so no second header clone is
	// needed here.
	clone := r.Clone(r.Context())
	if len(body) == 0 {
		clone.Body = http.NoBody
		clone.ContentLength = 0
	} else {
		clone.Body = io.NopCloser(bytes.NewReader(body))
		clone.ContentLength = int64(len(body))
		clone.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(body)), nil
		}
	}
	clone.Header.Del("Content-Length")
	return clone
}

const streamCopyBufferSize = 32 << 10

var flushCopyBufferPool = sync.Pool{
	New: func() any {
		buffer := make([]byte, streamCopyBufferSize)
		return &buffer
	},
}

var proxyCopyBufferPool = sync.Pool{
	New: func() any {
		buffer := make([]byte, streamCopyBufferSize)
		return &buffer
	},
}

type reverseProxyBufferPool struct{}

func (reverseProxyBufferPool) Get() []byte {
	return *proxyCopyBufferPool.Get().(*[]byte)
}

func (reverseProxyBufferPool) Put(buffer []byte) {
	if cap(buffer) < streamCopyBufferSize {
		return
	}
	buffer = buffer[:streamCopyBufferSize]
	proxyCopyBufferPool.Put(&buffer)
}

func FlushCopy(w http.ResponseWriter, r io.Reader) error {
	flusher, _ := w.(http.Flusher)
	bufferPtr := flushCopyBufferPool.Get().(*[]byte)
	defer flushCopyBufferPool.Put(bufferPtr)
	buffer := *bufferPtr
	for {
		n, readErr := r.Read(buffer)
		if n > 0 {
			if _, err := w.Write(buffer[:n]); err != nil {
				return err
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

// passthroughHeaders carries rate-limit signals from the upstream response to
// the downstream client without leaking upstream internals (auth, cookies, and
// provider-specific internals stay stripped). X-Request-ID is deliberately
// absent: the gateway owns that header and the upstream's value is forwarded
// under X-Upstream-Request-ID instead, so a client never receives two values.
var passthroughHeaders = []string{
	"Retry-After",
	"RateLimit-Limit",
	"RateLimit-Remaining",
	"RateLimit-Reset",
	"X-RateLimit-Limit",
	"X-RateLimit-Remaining",
	"X-RateLimit-Reset",
}

func httpHeaderToMap(h http.Header) map[string][]string {
	if h == nil {
		return nil
	}
	return map[string][]string(h)
}

func mapToHTTPHeader(h map[string][]string) http.Header {
	if h == nil {
		return nil
	}
	return http.Header(h)
}

func CopyPassthroughHeaders(dst, src http.Header) {
	for _, key := range passthroughHeaders {
		if value := src.Get(key); value != "" {
			dst.Set(key, value)
		}
	}
	copyUpstreamRequestID(dst, src)
}

// copyUpstreamRequestID keeps the upstream's correlation ID without colliding
// with the gateway's own. The gateway ID set by middleware.RequestID is
// authoritative for the client, so the upstream value moves to a distinct name
// that is visible in logs and on a provider support ticket.
func copyUpstreamRequestID(dst, src http.Header) {
	if upstreamID := src.Get("X-Request-ID"); upstreamID != "" {
		dst.Set("X-Upstream-Request-ID", upstreamID)
	}
}

func CopyTranslatedHeaders(dst, src http.Header) {
	if contentType := src.Get("Content-Type"); contentType != "" {
		dst.Set("Content-Type", contentType)
	} else {
		dst.Set("Content-Type", "application/json")
	}
	if cacheControl := src.Get("Cache-Control"); cacheControl != "" {
		dst.Set("Cache-Control", cacheControl)
	}
	CopyPassthroughHeaders(dst, src)
}

func CopyRetryAfter(dst, src http.Header) {
	if retryAfter := src.Get("Retry-After"); retryAfter != "" {
		dst.Set("Retry-After", retryAfter)
	}
	copyUpstreamRequestID(dst, src)
}

func TranslatedStreamError(body io.Reader, status int) (string, error) {
	data, err := io.ReadAll(io.LimitReader(body, MaxTranslatedStreamErrorBytes))
	if err != nil {
		return "", fmt.Errorf("read translated upstream error: %w", err)
	}
	return ErrorMessage(data, status), nil
}

// HandleTranslationError classifies a translation failure. llm.ResponseError
// failures happened after the upstream call succeeded and must never trigger
// fallback; llm.RequestError and llm.ErrUnsupported failures are pre-commit and may
// fall back when allowFallback is set.
func HandleTranslationError(w http.ResponseWriter, err error, allowFallback bool, codes ErrorCodes, writeError ErrorWriter) (bool, error) {
	if err == nil {
		return false, nil
	}
	var responseErr llm.ResponseError
	if errors.As(err, &responseErr) {
		writeError(w, http.StatusBadGateway, codes.Response, err.Error())
		return true, nil
	}
	var requestErr llm.RequestError
	if errors.As(err, &requestErr) {
		writeError(w, http.StatusBadRequest, codes.Request, err.Error())
		return true, nil
	}
	if errors.Is(err, llm.ErrUnsupported) {
		if allowFallback {
			return false, err
		}
		writeError(w, http.StatusBadRequest, codes.Unsupported, err.Error())
		return true, nil
	}
	return false, err
}

func WriteTranslatedResponse(w http.ResponseWriter, response provider.UpstreamCallResponse, allowFallback bool, codes ErrorCodes, writeError ErrorWriter) (bool, error) {
	if RetryableStatus(response.StatusCode) && allowFallback {
		return false, fmt.Errorf("retryable %s upstream status %d", codes.Label, response.StatusCode)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		CopyRetryAfter(w.Header(), mapToHTTPHeader(response.Header))
		writeError(w, response.StatusCode, codes.Upstream, ErrorMessage(response.Body, response.StatusCode))
		return true, nil
	}

	CopyTranslatedHeaders(w.Header(), mapToHTTPHeader(response.Header))
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(response.Body)
	return true, nil
}

const maxRetryableDrainBytes = 64 << 10

func drainRetryableBody(body io.ReadCloser) {
	if body == nil {
		return
	}
	_, _ = io.CopyN(io.Discard, body, maxRetryableDrainBytes)
}

func WriteTranslatedStreamResponse(w http.ResponseWriter, response provider.UpstreamStreamResponse, allowFallback bool, codes ErrorCodes, writeError ErrorWriter) (bool, error) {
	if response.Body == nil {
		return false, errors.New("translated stream returned no response body")
	}
	defer response.Body.Close()

	if RetryableStatus(response.StatusCode) && allowFallback {
		// Drain small retryable error bodies so HTTP/1.1 keep-alive connections
		// return to the idle pool for the next fallback attempt.
		drainRetryableBody(response.Body)
		return false, fmt.Errorf("retryable %s upstream status %d", codes.Label, response.StatusCode)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		message, readErr := TranslatedStreamError(response.Body, response.StatusCode)
		if readErr != nil {
			return false, readErr
		}
		CopyRetryAfter(w.Header(), mapToHTTPHeader(response.Header))
		writeError(w, response.StatusCode, codes.Upstream, message)
		return true, nil
	}

	if codes.ForceSSEHeaders {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		CopyRetryAfter(w.Header(), mapToHTTPHeader(response.Header))
	} else {
		CopyTranslatedHeaders(w.Header(), mapToHTTPHeader(response.Header))
	}
	w.WriteHeader(response.StatusCode)
	return true, FlushCopy(w, response.Body)
}

// Package proxyforward consolidates the reverse-proxy machinery shared by the
// per-protocol upstream proxies: bounded response headers, per-base-URL proxy
// caching, bearer-token resolution, and retryable-status detection for route
// fallback.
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
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		// The gateway forwards bytes transparently: do not inject an
		// Accept-Encoding header and decompress upstream responses on the
		// client's behalf.
		DisableCompression:     true,
		ForceAttemptHTTP2:      true,
		MaxIdleConns:           256,
		MaxIdleConnsPerHost:    64,
		IdleConnTimeout:        90 * time.Second,
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  0,
		MaxResponseHeaderBytes: MaxResponseHeaderBytes,
	}
}

func NewProxy(opts Options, bearerTokens BearerTokenResolver) *Proxy {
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

// proxyAttemptState carries the per-request values a cached ReverseProxy
// needs. It lives inside proxyAttemptContext so the hot path does not allocate
// separate Rewrite/ModifyResponse/ErrorHandler closure values per request.
type proxyAttemptState struct {
	target        provider.Target
	bearerToken   string
	allowFallback bool
	err           error
}

type proxyAttemptContextKey struct{}

type proxyAttemptContext struct {
	context.Context
	state proxyAttemptState
}

func (c *proxyAttemptContext) Value(key any) any {
	if key == (proxyAttemptContextKey{}) {
		return &c.state
	}
	return c.Context.Value(key)
}

type proxyEntry struct {
	normal   *httputil.ReverseProxy
	fallback *httputil.ReverseProxy
}

func (p *Proxy) ServeHTTPTo(w http.ResponseWriter, r *http.Request, target provider.Target, allowFallback bool) error {
	entry, err := p.proxyEntry(target.BaseURL)
	if err != nil {
		return fmt.Errorf("invalid %s upstream %q: %w", p.label, target.ID, err)
	}
	bearerToken, err := p.resolveBearerToken(r.Context(), target.ID)
	if err != nil {
		return err
	}

	reqCtx := &proxyAttemptContext{
		Context: r.Context(),
		state: proxyAttemptState{
			target:        target,
			bearerToken:   bearerToken,
			allowFallback: allowFallback,
		},
	}
	proxy := entry.normal
	if allowFallback {
		proxy = entry.fallback
	}
	noteRequestLogTarget(r.Context(), target)
	// WithContext copies only the Request struct; ReverseProxy itself deep
	// clones the request (URL + headers) before Rewrite, so the original
	// inbound request stays untouched for fallback retries.
	proxy.ServeHTTP(w, r.WithContext(reqCtx))
	return reqCtx.state.err
}

func (p *Proxy) proxyEntry(baseURL string) (*proxyEntry, error) {
	if cached, ok := p.proxies.Load(baseURL); ok {
		return cached.(*proxyEntry), nil
	}
	targetURL, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}
	rewrite := func(pr *httputil.ProxyRequest) { p.rewriteUpstreamRequest(pr, targetURL) }
	errorHandler := p.handleUpstreamError
	entry := &proxyEntry{
		// Headers the gateway owns must be rebuilt from the upstream response
		// rather than created by the proxy's internal copy, which appends and
		// would hand the client two values for one correlation ID.
		//
		// FlushInterval stays at zero: ReverseProxy already flushes immediately
		// for SSE and unknown-length streams, while buffered JSON responses
		// avoid allocating a per-request flush timer goroutine.
		normal: &httputil.ReverseProxy{
			Rewrite:        rewrite,
			Transport:      p.Transport,
			BufferPool:     reverseProxyBufferPool{},
			ModifyResponse: upstreamHeaderRewriter,
			ErrorHandler:   errorHandler,
		},
		fallback: &httputil.ReverseProxy{
			Rewrite:        rewrite,
			Transport:      p.Transport,
			BufferPool:     reverseProxyBufferPool{},
			ModifyResponse: p.modifyFallbackResponse,
			ErrorHandler:   errorHandler,
		},
	}
	actual, _ := p.proxies.LoadOrStore(baseURL, entry)
	return actual.(*proxyEntry), nil
}

func (p *Proxy) rewriteUpstreamRequest(pr *httputil.ProxyRequest, target *url.URL) {
	if state, ok := pr.In.Context().Value(proxyAttemptContextKey{}).(*proxyAttemptState); ok {
		out := pr.Out
		for _, header := range p.stripHeaders {
			out.Header.Del(header)
		}
		for key, value := range p.defaults {
			if value == "" || out.Header.Get(key) != "" {
				continue
			}
			out.Header.Set(key, value)
		}
		if len(p.stripQuery) > 0 {
			query := out.URL.Query()
			stripped := false
			for _, key := range p.stripQuery {
				if query.Has(key) {
					query.Del(key)
					stripped = true
				}
			}
			if stripped {
				out.URL.RawQuery = query.Encode()
			}
		}
		if p.apply != nil {
			p.apply(out, state.bearerToken, state.target)
		}
	}
	pr.SetURL(target)
	pr.SetXForwarded()
}

func (p *Proxy) modifyFallbackResponse(response *http.Response) error {
	if err := upstreamHeaderRewriter(response); err != nil {
		return err
	}
	if RetryableStatus(response.StatusCode) {
		drainRetryableBody(response.Body)
		return retryableStatusError{label: p.label, statusCode: response.StatusCode}
	}
	return nil
}

func (p *Proxy) handleUpstreamError(_ http.ResponseWriter, request *http.Request, err error) {
	state, _ := request.Context().Value(proxyAttemptContextKey{}).(*proxyAttemptState)
	var providerID string
	var allowFallback bool
	if state != nil {
		state.err = err
		providerID = state.target.ID
		allowFallback = state.allowFallback
	}
	var retryable retryableStatusError
	reason := "transport_error"
	if errors.As(err, &retryable) {
		reason = "retryable_status"
	}
	p.logger.Warn(p.logPrefix()+"upstream attempt failed",
		"provider", providerID,
		"upstream_model_fallback", allowFallback,
		"fallback_reason", reason,
		"request_id", request.Header.Get("X-Request-ID"),
		"upstream_status", retryable.statusCode,
		"error", err,
		"method", request.Method,
		"path", request.URL.Path,
	)
}

// upstreamHeaderRewriter keeps the gateway's correlation ID authoritative on
// the native proxy path. httputil.ReverseProxy's internal copyHeader uses
// Header.Add, so an upstream X-Request-ID would otherwise append to the value
// middleware.RequestID already wrote; move it to X-Upstream-Request-ID instead.
func upstreamHeaderRewriter(response *http.Response) error {
	if upstreamID := response.Header.Get("X-Request-ID"); upstreamID != "" {
		response.Header.Set("X-Upstream-Request-ID", upstreamID)
		response.Header.Del("X-Request-ID")
	}
	return nil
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

const maxResponseBodyBytes = 64 << 20

// RetryableStatus reports whether an upstream status permits route fallback.
// It delegates to the single provider-level policy so handler and usecase can
// never drift apart.
func RetryableStatus(status int) bool { return provider.RetryableStatus(status) }

type Client struct {
	httpClient              *http.Client
	defaultAnthropicVersion string
	bearerTokens            BearerTokenResolver
}

func NewClientWithBearerTokenResolver(defaultAnthropicVersion string, bearerTokens BearerTokenResolver) *Client {
	return &Client{httpClient: &http.Client{Transport: NewTransport()}, defaultAnthropicVersion: defaultAnthropicVersion, bearerTokens: bearerTokens}
}

func (c *Client) Do(ctx context.Context, target provider.Target, request provider.UpstreamCallRequest) (provider.UpstreamCallResponse, error) {
	stream, err := c.Stream(ctx, target, request)
	if err != nil {
		return provider.UpstreamCallResponse{}, err
	}
	defer stream.Body.Close()
	limited := io.LimitReader(stream.Body, maxResponseBodyBytes+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		return provider.UpstreamCallResponse{}, fmt.Errorf("read upstream response: %w", err)
	}
	if len(body) > maxResponseBodyBytes {
		return provider.UpstreamCallResponse{}, fmt.Errorf("upstream response exceeds %d byte translation limit", maxResponseBodyBytes)
	}
	return provider.UpstreamCallResponse{StatusCode: stream.StatusCode, Header: stream.Header, Body: body}, nil
}

func (c *Client) Stream(ctx context.Context, target provider.Target, request provider.UpstreamCallRequest) (provider.UpstreamStreamResponse, error) {
	base, err := url.Parse(target.BaseURL)
	if err != nil {
		return provider.UpstreamStreamResponse{}, fmt.Errorf("parse upstream %q URL: %w", target.ID, err)
	}
	endpoint := joinURL(base, request.Path, request.RawQuery)
	req, err := http.NewRequestWithContext(ctx, request.Method, endpoint.String(), bytes.NewReader(request.Body))
	if err != nil {
		return provider.UpstreamStreamResponse{}, fmt.Errorf("create upstream request: %w", err)
	}
	copySafeHeaders(req.Header, mapToHTTPHeader(request.Header))
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	bearerToken, err := c.resolveBearerToken(ctx, target.ID)
	if err != nil {
		return provider.UpstreamStreamResponse{}, err
	}
	applyCredentials(req.Header, target, bearerToken, c.defaultAnthropicVersion)
	noteRequestLogTarget(ctx, target)
	response, err := c.httpClient.Do(req)
	if err != nil {
		return provider.UpstreamStreamResponse{}, fmt.Errorf("execute upstream request: %w", err)
	}
	return provider.UpstreamStreamResponse{StatusCode: response.StatusCode, Header: httpHeaderToMap(response.Header.Clone()), Body: response.Body}, nil
}

func (c *Client) resolveBearerToken(ctx context.Context, providerID string) (string, error) {
	if c.bearerTokens == nil {
		return "", nil
	}
	token, found, err := c.bearerTokens.BearerToken(ctx, providerID)
	if err != nil {
		return "", fmt.Errorf("resolve upstream OAuth token: %w", err)
	}
	if !found {
		return "", nil
	}
	return token, nil
}

func joinURL(base *url.URL, requestPath, rawQuery string) *url.URL {
	result := *base
	if requestPath != "" {
		basePath := strings.TrimSuffix(result.Path, "/")
		childPath := strings.TrimPrefix(requestPath, "/")
		if basePath == "" {
			result.Path = "/" + childPath
		} else if childPath == "" {
			result.Path = basePath
		} else {
			result.Path = basePath + "/" + childPath
		}
	}
	result.RawQuery = rawQuery
	return &result
}

func copySafeHeaders(dst, src http.Header) {
	for _, key := range []string{"Accept", "Content-Type", "User-Agent", "X-Request-ID"} {
		for _, value := range src.Values(key) {
			dst.Add(key, value)
		}
	}
}

func applyCredentials(header http.Header, target provider.Target, bearerToken, defaultAnthropicVersion string) {
	if bearerToken != "" {
		header.Set("Authorization", "Bearer "+bearerToken)
		if target.EffectiveProtocol() == provider.ProtocolAnthropic && header.Get("Anthropic-Version") == "" && defaultAnthropicVersion != "" {
			header.Set("Anthropic-Version", defaultAnthropicVersion)
		}
		return
	}
	switch target.EffectiveProtocol() {
	case provider.ProtocolAnthropic:
		if target.APIKey != "" {
			header.Set("X-Api-Key", target.APIKey)
		}
		if header.Get("Anthropic-Version") == "" && defaultAnthropicVersion != "" {
			header.Set("Anthropic-Version", defaultAnthropicVersion)
		}
	case provider.ProtocolGemini:
		if target.APIKey != "" {
			header.Set("X-Goog-Api-Key", target.APIKey)
		}
	case provider.ProtocolOpenAI:
		if target.APIKey != "" {
			header.Set("Authorization", "Bearer "+target.APIKey)
		}
	}
}

const maxPublicErrorMessageBytes = 4 << 10

func ErrorMessage(body []byte, status int) string {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &envelope) == nil {
		if message := publicErrorMessage(envelope.Error.Message); message != "" {
			return message
		}
		if message := publicErrorMessage(envelope.Message); message != "" {
			return message
		}
	}
	return fmt.Sprintf("upstream returned HTTP %d", status)
}

func publicErrorMessage(message string) string {
	message = strings.TrimSpace(message)
	if message == "" || len(message) <= maxPublicErrorMessageBytes {
		return message
	}
	cut := maxPublicErrorMessageBytes
	for cut > 0 && !utf8.RuneStart(message[cut]) {
		cut--
	}
	return strings.TrimSpace(message[:cut]) + "…"
}

// ClientUpstream adapts the handler HTTP Client to the transport-neutral
// usecase.GatewayUpstream contract (header map conversion at the boundary;
// domain stays net/http-free).
type ClientUpstream struct{ client *Client }

// NewClientUpstream wraps the translation HTTP client for gateway use.
func NewClientUpstream(client *Client) ClientUpstream { return ClientUpstream{client: client} }

func (u ClientUpstream) Do(ctx context.Context, target provider.Target, request dto.UpstreamRequest) (dto.UpstreamResponse, error) {
	if u.client == nil {
		return dto.UpstreamResponse{}, context.Canceled
	}
	response, err := u.client.Do(ctx, target, provider.UpstreamCallRequest{
		Method:   request.Method,
		Path:     request.Path,
		RawQuery: request.RawQuery,
		Header:   request.Header,
		Body:     request.Body,
	})
	if err != nil {
		return dto.UpstreamResponse{}, err
	}
	return dto.UpstreamResponse{StatusCode: response.StatusCode, Header: response.Header, Body: response.Body}, nil
}

var _ usecase.GatewayUpstream = ClientUpstream{}

// RuntimeTranslator adapts the handler Runtime (canonical-IR codecs +
// translate functions) to the transport-neutral usecase.GatewayTranslator
// contract. The handler still owns HTTP framing; the usecase owns the
// pre-commit fallback decision over DTOs.
type RuntimeTranslator struct{ runtime *Runtime }

// NewRuntimeTranslator wraps the translation runtime for gateway use.
func NewRuntimeTranslator(runtime *Runtime) RuntimeTranslator {
	return RuntimeTranslator{runtime: runtime}
}

func (t RuntimeTranslator) Supports(source, target provider.Protocol, operation string) bool {
	switch source {
	case provider.ProtocolOpenAI:
		switch target {
		case provider.ProtocolAnthropic:
			return operation == "/v1/chat/completions" || operation == "/v1/responses"
		case provider.ProtocolGemini:
			return operation == "/v1/chat/completions" || operation == "/v1/responses"
		}
	case provider.ProtocolAnthropic:
		switch target {
		case provider.ProtocolOpenAI:
			return operation == "/v1/messages" || operation == "/v1/messages/count_tokens"
		case provider.ProtocolGemini:
			return operation == "/v1/messages" || operation == "/v1/messages/count_tokens"
		}
	case provider.ProtocolGemini:
		switch target {
		case provider.ProtocolOpenAI, provider.ProtocolAnthropic:
			return true
		}
	}
	return false
}

func (t RuntimeTranslator) TranslateRequest(ctx context.Context, source, target provider.Protocol, operation, model string, body []byte) (dto.UpstreamRequest, error) {
	_ = ctx
	switch source {
	case provider.ProtocolOpenAI:
		switch target {
		case provider.ProtocolAnthropic:
			switch operation {
			case "/v1/chat/completions":
				return openAIChatToAnthropicRequest(model, body)
			case "/v1/responses":
				return openAIResponsesToAnthropicRequest(model, body)
			}
		case provider.ProtocolGemini:
			switch operation {
			case "/v1/chat/completions":
				return openAIChatToGeminiRequest(model, body)
			case "/v1/responses":
				return openAIResponsesToGeminiRequest(model, body)
			}
		}
	case provider.ProtocolAnthropic:
		switch target {
		case provider.ProtocolOpenAI:
			switch operation {
			case "/v1/messages", "/v1/messages/count_tokens":
				return anthropicMessagesToOpenAIRequest(model, body)
			}
		case provider.ProtocolGemini:
			switch operation {
			case "/v1/messages", "/v1/messages/count_tokens":
				return anthropicMessagesToGeminiRequest(model, body)
			}
		}
	case provider.ProtocolGemini:
		switch target {
		case provider.ProtocolOpenAI:
			return geminiGenerateContentToOpenAIRequest(model, operation, body)
		case provider.ProtocolAnthropic:
			return geminiGenerateContentToAnthropicRequest(model, operation, body)
		}
	}
	return dto.UpstreamRequest{}, llm.CompatibilityError{Feature: "operation", Reason: "no translation " + string(source) + " -> " + string(target) + " for " + operation}
}

func (t RuntimeTranslator) TranslateResponse(ctx context.Context, source, target provider.Protocol, operation string, body []byte) ([]byte, error) {
	_ = ctx
	switch source {
	case provider.ProtocolOpenAI:
		switch target {
		case provider.ProtocolAnthropic:
			return anthropicToOpenAIResponse(operation, body)
		case provider.ProtocolGemini:
			return geminiToOpenAIResponse(operation, body)
		}
	case provider.ProtocolAnthropic:
		switch target {
		case provider.ProtocolOpenAI:
			return openAIToAnthropicResponse(operation, body)
		case provider.ProtocolGemini:
			return geminiToAnthropicResponse(operation, body)
		}
	case provider.ProtocolGemini:
		switch target {
		case provider.ProtocolOpenAI:
			return openAIToGeminiResponse(operation, body)
		case provider.ProtocolAnthropic:
			return anthropicToGeminiResponse(operation, body)
		}
	}
	return nil, llm.CompatibilityError{Feature: "operation", Reason: "no translation " + string(source) + " -> " + string(target) + " for " + operation}
}

func unsupportedOp(source, target provider.Protocol, operation string) error {
	return llm.CompatibilityError{Feature: "operation", Reason: "no translation " + string(source) + " -> " + string(target) + " for " + operation}
}

func openAIChatToAnthropicRequest(model string, body []byte) (dto.UpstreamRequest, error) {
	request, err := DecodeChatRequest(body)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = translate.OpenAIToAnthropicRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, err
	}
	encoded, err := EncodeMessagesRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	return dto.UpstreamRequest{Method: "POST", Path: "/v1/messages", Body: encoded}, nil
}

func openAIResponsesToAnthropicRequest(model string, body []byte) (dto.UpstreamRequest, error) {
	request, err := DecodeResponsesRequest(body)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = translate.ResponsesToAnthropicRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, err
	}
	encoded, err := EncodeMessagesRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	return dto.UpstreamRequest{Method: "POST", Path: "/v1/messages", Body: encoded}, nil
}

func openAIChatToGeminiRequest(model string, body []byte) (dto.UpstreamRequest, error) {
	request, err := DecodeChatRequest(body)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = translate.OpenAIToGeminiRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, err
	}
	encoded, err := EncodeGenerateContentRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	path, err := GenerateContentPath(model)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	return dto.UpstreamRequest{Method: "POST", Path: path, Body: encoded}, nil
}

func openAIResponsesToGeminiRequest(model string, body []byte) (dto.UpstreamRequest, error) {
	request, err := DecodeResponsesRequest(body)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = translate.ResponsesToGeminiRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, err
	}
	encoded, err := EncodeGenerateContentRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	path, err := GenerateContentPath(model)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	return dto.UpstreamRequest{Method: "POST", Path: path, Body: encoded}, nil
}

func anthropicMessagesToOpenAIRequest(model string, body []byte) (dto.UpstreamRequest, error) {
	request, err := DecodeMessagesRequest(body)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = translate.AnthropicToOpenAIRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, err
	}
	encoded, err := EncodeChatRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	return dto.UpstreamRequest{Method: "POST", Path: "/v1/chat/completions", Body: encoded}, nil
}

func anthropicMessagesToGeminiRequest(model string, body []byte) (dto.UpstreamRequest, error) {
	request, err := DecodeMessagesRequest(body)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = translate.AnthropicToGeminiRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, err
	}
	encoded, err := EncodeGenerateContentRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	path, err := GenerateContentPath(model)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	return dto.UpstreamRequest{Method: "POST", Path: path, Body: encoded}, nil
}

func geminiGenerateContentToOpenAIRequest(model, operation string, body []byte) (dto.UpstreamRequest, error) {
	if !isGeminiChatOperation(operation) {
		return dto.UpstreamRequest{}, unsupportedOp(provider.ProtocolGemini, provider.ProtocolOpenAI, operation)
	}
	request, err := DecodeGenerateContentRequest(body)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = translate.GeminiToOpenAIRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, err
	}
	encoded, err := EncodeChatRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	return dto.UpstreamRequest{Method: "POST", Path: "/v1/chat/completions", Body: encoded}, nil
}

func geminiGenerateContentToAnthropicRequest(model, operation string, body []byte) (dto.UpstreamRequest, error) {
	_ = operation
	request, err := DecodeGenerateContentRequest(body)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	request.Model = model
	request, err = translate.GeminiToAnthropicRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, err
	}
	encoded, err := EncodeMessagesRequest(request)
	if err != nil {
		return dto.UpstreamRequest{}, llm.WrapRequest(err)
	}
	return dto.UpstreamRequest{Method: "POST", Path: "/v1/messages", Body: encoded}, nil
}

func isGeminiChatOperation(operation string) bool {
	if operation == "generateContent" || operation == "streamGenerateContent" {
		return true
	}
	return strings.Contains(operation, ":generateContent") || strings.Contains(operation, ":streamGenerateContent")
}

func anthropicToOpenAIResponse(operation string, body []byte) ([]byte, error) {
	switch operation {
	case "/v1/chat/completions":
		canonical, err := DecodeMessagesResponse(body)
		if err != nil {
			return nil, llm.WrapResponse(err)
		}
		canonical, err = translate.AnthropicToOpenAIResponse(canonical)
		if err != nil {
			return nil, llm.WrapResponse(err)
		}
		return EncodeChatResponse(canonical)
	case "/v1/responses":
		canonical, err := DecodeMessagesResponse(body)
		if err != nil {
			return nil, llm.WrapResponse(err)
		}
		canonical, err = translate.AnthropicToResponsesResponse(canonical)
		if err != nil {
			return nil, llm.WrapResponse(err)
		}
		return EncodeResponsesResponse(canonical)
	default:
		return nil, unsupportedOp(provider.ProtocolOpenAI, provider.ProtocolAnthropic, operation)
	}
}

func geminiToOpenAIResponse(operation string, body []byte) ([]byte, error) {
	switch operation {
	case "/v1/chat/completions":
		canonical, err := DecodeGenerateContentResponse(body)
		if err != nil {
			return nil, llm.WrapResponse(err)
		}
		canonical, err = translate.GeminiToOpenAIResponse(canonical)
		if err != nil {
			return nil, llm.WrapResponse(err)
		}
		return EncodeChatResponse(canonical)
	case "/v1/responses":
		canonical, err := DecodeGenerateContentResponse(body)
		if err != nil {
			return nil, llm.WrapResponse(err)
		}
		canonical, err = translate.GeminiToResponsesResponse(canonical)
		if err != nil {
			return nil, llm.WrapResponse(err)
		}
		return EncodeResponsesResponse(canonical)
	default:
		return nil, unsupportedOp(provider.ProtocolOpenAI, provider.ProtocolGemini, operation)
	}
}

func openAIToAnthropicResponse(operation string, body []byte) ([]byte, error) {
	switch operation {
	case "/v1/messages", "/v1/messages/count_tokens":
		canonical, err := DecodeMessagesResponse(body)
		if err != nil {
			return nil, llm.WrapResponse(err)
		}
		canonical, err = translate.AnthropicToOpenAIResponse(canonical)
		if err != nil {
			return nil, llm.WrapResponse(err)
		}
		return EncodeChatResponse(canonical)
	default:
		return nil, unsupportedOp(provider.ProtocolAnthropic, provider.ProtocolOpenAI, operation)
	}
}

func geminiToAnthropicResponse(operation string, body []byte) ([]byte, error) {
	switch operation {
	case "/v1/messages", "/v1/messages/count_tokens":
		canonical, err := DecodeGenerateContentResponse(body)
		if err != nil {
			return nil, llm.WrapResponse(err)
		}
		canonical, err = translate.GeminiToAnthropicResponse(canonical)
		if err != nil {
			return nil, llm.WrapResponse(err)
		}
		return EncodeMessagesResponse(canonical)
	default:
		return nil, unsupportedOp(provider.ProtocolAnthropic, provider.ProtocolGemini, operation)
	}
}

func openAIToGeminiResponse(operation string, body []byte) ([]byte, error) {
	canonical, err := DecodeChatResponse(body)
	if err != nil {
		return nil, llm.WrapResponse(err)
	}
	canonical, err = translate.OpenAIToGeminiResponse(canonical)
	if err != nil {
		return nil, llm.WrapResponse(err)
	}
	_ = operation
	return EncodeGenerateContentResponse(canonical)
}

func anthropicToGeminiResponse(operation string, body []byte) ([]byte, error) {
	canonical, err := DecodeMessagesResponse(body)
	if err != nil {
		return nil, llm.WrapResponse(err)
	}
	canonical, err = translate.AnthropicToGeminiResponse(canonical)
	if err != nil {
		return nil, llm.WrapResponse(err)
	}
	_ = operation
	return EncodeGenerateContentResponse(canonical)
}

// serveGatewayBuffered is the single shared validate -> usecase -> respond
// path for buffered cross-protocol attempts. Protocol handlers delegate here
// with their own protocol/error-writer/codes so fallback and response writing
// cannot drift between OpenAI/Anthropic/Gemini surfaces.
func serveGatewayBuffered(w http.ResponseWriter, r *http.Request, body []byte, attempt provider.Attempt, allowFallback bool, codes ErrorCodes, protocol provider.Protocol, gateway GatewayExecutor, onError func(http.ResponseWriter, error, bool) (bool, error), writeError ErrorWriter) (bool, error) {
	result, err := gateway.ExecuteAttempt(r.Context(), dto.GatewayAttempt{
		Protocol:  protocol,
		Operation: r.URL.Path,
		TargetID:  attempt.Target.ID,
		Target:    attempt.Target.EffectiveProtocol(),
		BaseURL:   attempt.Target.BaseURL,
		APIKey:    attempt.Target.APIKey,
		Model:     attempt.Model,
		Header:    httpHeaderToMap(r.Header),
		Body:      body,
	})
	if err != nil {
		return onError(w, err, allowFallback)
	}
	return WriteTranslatedResponse(w, provider.UpstreamCallResponse{
		StatusCode: result.StatusCode,
		Header:     result.Header,
		Body:       result.Body,
	}, allowFallback, codes, writeError)
}

var _ usecase.GatewayTranslator = RuntimeTranslator{}

// GatewayServiceExecutor adapts dto.GatewayAttempt/Result to the handler
// GatewayExecutor surface (validate -> usecase -> respond).
type GatewayServiceExecutor struct{ service *usecase.GatewayService }

// NewGatewayServiceExecutor wraps the gateway service for protocol handlers.
func NewGatewayServiceExecutor(service *usecase.GatewayService) GatewayServiceExecutor {
	return GatewayServiceExecutor{service: service}
}

func (e GatewayServiceExecutor) ExecuteAttempt(ctx context.Context, attempt dto.GatewayAttempt) (dto.GatewayResult, error) {
	if e.service == nil {
		return dto.GatewayResult{}, context.Canceled
	}
	response, err := e.service.ExecuteAttempt(ctx, attempt)
	if err != nil {
		return dto.GatewayResult{}, err
	}
	return dto.GatewayResult(response), nil
}
