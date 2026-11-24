package handler

import "net/http"

// OpenAIHandler is the already-wired OpenAI protocol handler surface.
type OpenAIHandler struct {
	Handler http.Handler
}

// AnthropicHandler is the already-wired Anthropic protocol handler surface.
type AnthropicHandler struct {
	Handler http.Handler
}

// GeminiHandler is the already-wired Gemini protocol handler surface.
type GeminiHandler struct {
	Handler http.Handler
}
