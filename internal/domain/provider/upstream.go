package provider

import "context"

// UpstreamCallRequest is the translated-call envelope (transport-neutral:
// headers as string slices so domain stays net/http-free).
type UpstreamCallRequest struct {
	Method   string
	Path     string
	RawQuery string
	Header   map[string][]string
	Body     []byte
}

// UpstreamCallResponse is the translated-call result.
type UpstreamCallResponse struct {
	StatusCode int
	Header     map[string][]string
	Body       []byte
}

// UpstreamStreamResponse is the translated streaming result. Body stays an
// opaque reader owned by the transport layer.
type UpstreamStreamResponse struct {
	StatusCode int
	Header     map[string][]string
	Body       StreamBody
}

// StreamBody is the transport-owned streamed response body.
type StreamBody interface {
	Read([]byte) (int, error)
	Close() error
}

// UpstreamClient executes translated upstream calls.
type UpstreamClient interface {
	Do(context.Context, Target, UpstreamCallRequest) (UpstreamCallResponse, error)
	Stream(context.Context, Target, UpstreamCallRequest) (UpstreamStreamResponse, error)
}
