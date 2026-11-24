package handler

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

const maxResponseBodyBytes = 64 << 20

// UpstreamCallRequest is the translated-call envelope. Native passthrough
// keeps using the reverse-proxy fast path.
type UpstreamCallRequest struct {
	Method   string
	Path     string
	RawQuery string
	Header   http.Header
	Body     []byte
}

// UpstreamCallResponse is the translated-call result.
type UpstreamCallResponse struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// UpstreamStreamResponse is the translated streaming result.
type UpstreamStreamResponse struct {
	StatusCode int
	Header     http.Header
	Body       io.ReadCloser
}

// UpstreamClient executes translated upstream calls.
type UpstreamClient interface {
	Do(context.Context, provider.Target, UpstreamCallRequest) (UpstreamCallResponse, error)
	Stream(context.Context, provider.Target, UpstreamCallRequest) (UpstreamStreamResponse, error)
}

// RetryableStatus reports whether an upstream status permits route fallback.
func RetryableStatus(status int) bool {
	switch status {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout,
		529:
		return true
	default:
		return false
	}
}

type Client struct {
	httpClient              *http.Client
	defaultAnthropicVersion string
	bearerTokens            BearerTokenResolver
}

func NewClientWithBearerTokenResolver(defaultAnthropicVersion string, bearerTokens BearerTokenResolver) *Client {
	return &Client{httpClient: &http.Client{Transport: NewTransport()}, defaultAnthropicVersion: defaultAnthropicVersion, bearerTokens: bearerTokens}
}

func (c *Client) Do(ctx context.Context, target provider.Target, request UpstreamCallRequest) (UpstreamCallResponse, error) {
	stream, err := c.Stream(ctx, target, request)
	if err != nil {
		return UpstreamCallResponse{}, err
	}
	defer stream.Body.Close()
	limited := io.LimitReader(stream.Body, maxResponseBodyBytes+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		return UpstreamCallResponse{}, fmt.Errorf("read upstream response: %w", err)
	}
	if len(body) > maxResponseBodyBytes {
		return UpstreamCallResponse{}, fmt.Errorf("upstream response exceeds %d byte translation limit", maxResponseBodyBytes)
	}
	return UpstreamCallResponse{StatusCode: stream.StatusCode, Header: stream.Header, Body: body}, nil
}

func (c *Client) Stream(ctx context.Context, target provider.Target, request UpstreamCallRequest) (UpstreamStreamResponse, error) {
	base, err := url.Parse(target.BaseURL)
	if err != nil {
		return UpstreamStreamResponse{}, fmt.Errorf("parse upstream %q URL: %w", target.ID, err)
	}
	endpoint := joinURL(base, request.Path, request.RawQuery)
	req, err := http.NewRequestWithContext(ctx, request.Method, endpoint.String(), bytes.NewReader(request.Body))
	if err != nil {
		return UpstreamStreamResponse{}, fmt.Errorf("create upstream request: %w", err)
	}
	copySafeHeaders(req.Header, request.Header)
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	bearerToken, err := c.resolveBearerToken(ctx, target.ID)
	if err != nil {
		return UpstreamStreamResponse{}, err
	}
	applyCredentials(req.Header, target, bearerToken, c.defaultAnthropicVersion)
	response, err := c.httpClient.Do(req)
	if err != nil {
		return UpstreamStreamResponse{}, fmt.Errorf("execute upstream request: %w", err)
	}
	return UpstreamStreamResponse{StatusCode: response.StatusCode, Header: response.Header.Clone(), Body: response.Body}, nil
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
