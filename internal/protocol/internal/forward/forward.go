// Package forward consolidates the request-replay, header, and translated
// response helpers shared by the OpenAI, Anthropic, and Gemini protocol
// handlers, so fallback and response-writing behavior cannot drift between
// them.
package forward

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	apptranslation "github.com/phongsathornpt/kokekokkor/internal/application/translation"
	"github.com/phongsathornpt/kokekokkor/internal/application/upstream"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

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

func CloneWithBody(r *http.Request, body []byte) *http.Request {
	clone := r.Clone(r.Context())
	clone.Header = r.Header.Clone()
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

func FlushCopy(w http.ResponseWriter, r io.Reader) error {
	flusher, _ := w.(http.Flusher)
	buffer := make([]byte, 32<<10)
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

// passthroughHeaders carries correlation and rate-limit signals from the
// upstream response to the downstream client without leaking upstream
// internals (auth, cookies, provider-specific internals stay stripped).
var passthroughHeaders = []string{
	"X-Request-ID",
	"Retry-After",
	"RateLimit-Limit",
	"RateLimit-Remaining",
	"RateLimit-Reset",
	"X-RateLimit-Limit",
	"X-RateLimit-Remaining",
	"X-RateLimit-Reset",
}

func CopyPassthroughHeaders(dst, src http.Header) {
	for _, key := range passthroughHeaders {
		if value := src.Get(key); value != "" {
			dst.Set(key, value)
		}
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
	if requestID := src.Get("X-Request-ID"); requestID != "" {
		dst.Set("X-Request-ID", requestID)
	}
}

func TranslatedStreamError(body io.Reader, status int) (string, error) {
	data, err := io.ReadAll(io.LimitReader(body, MaxTranslatedStreamErrorBytes))
	if err != nil {
		return "", fmt.Errorf("read translated upstream error: %w", err)
	}
	return upstream.ErrorMessage(data, status), nil
}

// HandleTranslationError classifies a translation failure. ResponseError
// failures happened after the upstream call succeeded and must never trigger
// fallback; RequestError and ErrUnsupported failures are pre-commit and may
// fall back when allowFallback is set.
func HandleTranslationError(w http.ResponseWriter, err error, allowFallback bool, codes ErrorCodes, writeError ErrorWriter) (bool, error) {
	if err == nil {
		return false, nil
	}
	var responseErr apptranslation.ResponseError
	if errors.As(err, &responseErr) {
		writeError(w, http.StatusBadGateway, codes.Response, err.Error())
		return true, nil
	}
	var requestErr apptranslation.RequestError
	if errors.As(err, &requestErr) {
		writeError(w, http.StatusBadRequest, codes.Request, err.Error())
		return true, nil
	}
	if errors.Is(err, apptranslation.ErrUnsupported) {
		if allowFallback {
			return false, err
		}
		writeError(w, http.StatusBadRequest, codes.Unsupported, err.Error())
		return true, nil
	}
	return false, err
}

func WriteTranslatedResponse(w http.ResponseWriter, response upstream.Response, allowFallback bool, codes ErrorCodes, writeError ErrorWriter) (bool, error) {
	if upstream.RetryableStatus(response.StatusCode) && allowFallback {
		return false, fmt.Errorf("retryable %s upstream status %d", codes.Label, response.StatusCode)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		CopyRetryAfter(w.Header(), response.Header)
		writeError(w, response.StatusCode, codes.Upstream, upstream.ErrorMessage(response.Body, response.StatusCode))
		return true, nil
	}

	CopyTranslatedHeaders(w.Header(), response.Header)
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(response.Body)
	return true, nil
}

func WriteTranslatedStreamResponse(w http.ResponseWriter, response upstream.StreamResponse, allowFallback bool, codes ErrorCodes, writeError ErrorWriter) (bool, error) {
	if response.Body == nil {
		return false, errors.New("translated stream returned no response body")
	}
	defer response.Body.Close()

	if upstream.RetryableStatus(response.StatusCode) && allowFallback {
		return false, fmt.Errorf("retryable %s upstream status %d", codes.Label, response.StatusCode)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		message, readErr := TranslatedStreamError(response.Body, response.StatusCode)
		if readErr != nil {
			return false, readErr
		}
		CopyRetryAfter(w.Header(), response.Header)
		writeError(w, response.StatusCode, codes.Upstream, message)
		return true, nil
	}

	if codes.ForceSSEHeaders {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		CopyRetryAfter(w.Header(), response.Header)
	} else {
		CopyTranslatedHeaders(w.Header(), response.Header)
	}
	w.WriteHeader(response.StatusCode)
	return true, FlushCopy(w, response.Body)
}
