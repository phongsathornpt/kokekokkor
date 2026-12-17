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
// Stored-response persistence follows the same rule: the runtime reaches
// storage through usecase.ResponseStateService, never through the
// responsestate.Store behind it (archtest rejects a responsestate.Store
// reference here). The handler still owns the policy around storage — which
// turns to keep, the retention window, how history is bounded — because that is
// request semantics, not persistence.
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
// Single-package rule: handler stays one Go package. Do not introduce handler
// subpackages; runtime needs codecs and handlers need runtime, so a split would
// cycle. Admin HTML lives in internal/web (feature packages); run `make templ`
// after editing .templ files. Handler admin code is split across
// admin.handler.go (core) and admin.{providers,routes,mitm,overview,diagnostics,
// auth,oauth,server,mutation}.handler.go in this same package. Grouping is one
// dotted file per surface per concern, so a reader goes to the file named after
// what they are changing:
//
//  1. openai.dispatch.handler.go — OpenAI entrypoint, route-plan attempt loop,
//     native fast path, cross-protocol attempt selection.
//  2. openai.codec.handler.go — chat/completions buffered request/response codec.
//  3. openai.stream.handler.go — chat/completions and responses SSE codecs.
//  4. openai.responses.handler.go — POST /v1/responses plus the stored-state
//     surface (/v1/responses/*, /v1/conversations*).
//  5. openai.realtime.handler.go — OpenAI Realtime WebSocket codec.
//  6. anthropic.handler.go — Anthropic surface: entrypoint dispatch,
//     messages->openai/gemini, codecs, proxy.
//  7. gemini.dispatch.handler.go — Gemini entrypoint, path/model rewriting,
//     route-plan attempt loop, native fast path, cross-protocol attempts.
//  8. gemini.codec.handler.go — :generateContent / :streamGenerateContent codecs.
//  9. gemini.live.handler.go — Gemini Live (BidiGenerateContent) codec and the
//     WebSocket bridge used for OpenAI Realtime sessions.
//  10. health.handler.go — Health/redirect edge.
//  11. runtime.dispatch.handler.go — per-direction translate -> upstream ->
//     translate-back entry points, buffered and streaming.
//  12. runtime.background.handler.go — background response jobs.
//  13. runtime.state.handler.go — stored responses, conversations, state plans.
//  14. runtime.realtime.handler.go — OpenAI Realtime -> Gemini Live session state.
//  15. routing.handler.go — Route table, upstream envelope, shared forward helpers.
//  16. admin.handler.go + admin.*.handler.go — Admin/OAuth/server/auth edge surfaces,
//     split by feature (providers, routes, mitm, overview, diagnostics, auth, oauth,
//     server, mutation).
//  17. wire.handler.go — Shared wire/transport (SSE, wire utils, WS).
//
// The split is by concern, not by size ceiling: a file that grows again should
// grow along one of these seams. Pure canonical IR mapping lives in
// internal/translate (see that package's doc); this package only calls it and
// owns all HTTP/response-commit behavior and pre-commit fallback decisions.
//
// Gateway delegation: handlers resolve the route plan and iterate fallbacks;
// each cross-protocol buffered attempt delegates translate -> upstream ->
// translate-back to usecase.GatewayService.ExecuteAttempt via
// GatewayServiceExecutor (see routing.handler.go adapters).
package handler
