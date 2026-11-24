// Package handler contains thin per-surface adapters for the flat
// clean-architecture edge:
//
//	router (route tree) -> handler (protocol/admin/oauth) ->
//	usecase (application services) -> repository (persistence contracts).
//
// Concrete usecase services live in internal/usecase; persistence in internal/repository;
// this package only exposes already-built http.Handlers behind auth and
// middleware scopes.
//
// Single-package rule: handler stays one Go package (approx 104 files). Do not
// introduce handler subpackages; runtime needs codecs and handlers need
// runtime/translate, so a split would cycle. Grouping is by filename prefix
// only, enforced by archtest.TestHandlerFileGroups. Entry points group by endpoint
// name into dotted single handlers (openai.handler.go, anthropic.handler.go,
// gemini.handler.go, health.handler.go):
//
//  1. openai.handler.go — OpenAI entrypoint dispatch + POST /v1/chat/completions +
//     POST /v1/responses + /v1/responses/* + /v1/conversations* + per-upstream dispatch +
//     OpenAI-compatible native proxy.
//  2. openai_realtime*.go — Endpoint GET /v1/realtime (WebSocket) + event codecs.
//  3. openai_chat_*, openai_responses_*, openai_conversation_codec.go, openai_model.go — OpenAI wire codecs.
//  4. anthropic.handler.go — Anthropic entrypoint dispatch + POST /v1/messages ->
//     OpenAI upstream + POST /v1/messages -> Gemini upstream + native proxy.
//  5. anthropic_messages_*, anthropic_model.go — Anthropic wire codecs.
//  6. gemini.handler.go — Gemini entrypoint dispatch + :generateContent/
//     :streamGenerateContent -> OpenAI upstream + -> Anthropic upstream + native proxy.
//  7. gemini_request/response/parts/stream/wire/live*.go — Gemini wire codecs.
//  8. translate_* — Pure canonical IR mapping (internal/domain/llm only, no net/http).
//  9. runtime_* + runtime.go — Translation runtime orchestration (net/http allowed), conversation/background/state.
//  10. routing_*, upstream_*, proxyforward.go, forward*.go — Routing table, upstream envelope, shared forward helpers.
//  11. admin.go, admin_*.go, oauth_*.go, server.go, server_middleware.go, auth.go, health.handler.go, log.go, fiber.go — Edge surfaces.
//  12. sse.go, wireutil.go, ws_conn.go, ws_handshake.go, realtime_gemini.go — Shared wire/transport.
//
// translate_* must stay net/http-free; runtime_* and endpoint/dispatch files own
// all HTTP/response-commit behavior and pre-commit fallback decisions.
package handler
