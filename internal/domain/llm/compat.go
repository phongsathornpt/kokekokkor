package llm

import "errors"

// ErrUnsupported marks a cross-protocol feature that cannot be mapped
// losslessly to the target provider. Callers must surface it explicitly
// (pre-commit fallback) instead of silently approximating.
var ErrUnsupported = errors.New("unsupported cross-protocol feature")

// CompatibilityError rejects an unsupported cross-protocol feature before
// any upstream request is executed, allowing fallback to the next route.
type CompatibilityError struct {
	Feature string
	Reason  string
}

func (e CompatibilityError) Error() string {
	if e.Reason == "" {
		return ErrUnsupported.Error() + ": " + e.Feature
	}
	return ErrUnsupported.Error() + ": " + e.Feature + ": " + e.Reason
}

func (e CompatibilityError) Unwrap() error { return ErrUnsupported }

// ResponseError marks a failure after an upstream request succeeded.
// Callers must not fall back; retrying could duplicate a generation.
type ResponseError struct {
	Err error
}

func (e ResponseError) Error() string { return "translate upstream response: " + e.Err.Error() }
func (e ResponseError) Unwrap() error { return e.Err }

// WrapResponse tags post-commit upstream failures as non-retryable.
func WrapResponse(err error) error {
	if err == nil {
		return nil
	}
	return ResponseError{Err: err}
}

// RequestError marks malformed or unencodable client input before any
// upstream request has been sent.
type RequestError struct {
	Err error
}

func (e RequestError) Error() string { return "translate client request: " + e.Err.Error() }
func (e RequestError) Unwrap() error { return e.Err }

// WrapRequest tags pre-commit client-input failures.
func WrapRequest(err error) error {
	if err == nil {
		return nil
	}
	return RequestError{Err: err}
}

// ResponsesStreamOptions carries Responses streaming controls.
type ResponsesStreamOptions struct {
	IncludeObfuscation bool
	BufferRefusals     bool
}

// OpenAIStreamOptions carries Chat-Completions streaming controls.
type OpenAIStreamOptions struct {
	IncludeUsage bool
}
