// Package handler contains thin per-surface adapters for the flat
// clean-architecture edge:
//
//	router (route tree) -> handler (protocol/admin/oauth) ->
//	usecase (application services) -> repository (persistence contracts).
//
// Handler rule: validate -> usecase -> respond only. Each handler validates
// the incoming request (wire decode, auth scope, bounded limits,
// compatibility check), sends a domain/dto payload to a usecase, then writes
// the usecase result as the HTTP response. Handlers never touch repository,
// database/sql, modernc.org/sqlite, or secretbox; persistence and sealing
// stay in usecase/repository (enforced by archtest).
//
// Concrete usecase services live in internal/usecase; persistence in internal/repository;
// this package only exposes already-built http.Handlers behind auth and
// middleware scopes.
//
// Single-constructor rule: each handler type exposes exactly one exported New
// constructor (optional dependencies fold into its parameter list; WithGateway
// stays as the only chained option). Twin constructors (New/NewWith...,
// New/NewWithOptions, exported/unexported pairs) are forbidden.
//
// Dispatch style: each protocol handler owns ServeHTTP -> serveUpstreamAttempts
// -> serveNativeAttempt plus per-upstream serveXxxAttempt helpers split into
// Stream/Buffered pairs. serveNativeAttempt reports (done, err): done=true
// means the response was committed; err is always a pre-commit failure.
//
// Single-package rule: handler stays one Go package (9 files + tests). Do not
// introduce handler subpackages; runtime needs codecs and handlers need
// runtime/translate, so a split would cycle. Grouping is one dotted file per
// surface, enforced by archtest.TestHandlerFileGroups:
//
//  1. openai.handler.go — OpenAI surface: entrypoint dispatch, chat/completions,
//     responses, stored state, realtime, codecs, compat proxy.
//  2. anthropic.handler.go — Anthropic surface: entrypoint dispatch,
//     messages->openai/gemini, codecs, proxy.
//  3. gemini.handler.go — Gemini surface: entrypoint dispatch,
//     generateContent->openai/anthropic, codecs, live, proxy.
//  4. health.handler.go — Health/redirect edge.
//  5. translate.handler.go — Pure canonical IR mapping (internal/domain/llm only, net/http-free).
//  6. runtime.handler.go — Translation runtime orchestration, fallback, background/conversation/state.
//  7. routing.handler.go — Route table, upstream envelope, shared forward helpers.
//  8. admin.handler.go — Admin/OAuth/server/auth edge surfaces + fiber adapter.
//  9. wire.handler.go — Shared wire/transport (SSE, wire utils, WS).
//
// translate.handler.go must stay net/http-free; runtime/endpoint files own
// all HTTP/response-commit behavior and pre-commit fallback decisions.
//
// Gateway delegation: handlers resolve the route plan and iterate fallbacks;
// each cross-protocol buffered attempt delegates translate -> upstream ->
// translate-back to usecase.GatewayService.ExecuteAttempt via
// GatewayServiceExecutor (see routing.handler.go adapters).
package handler
