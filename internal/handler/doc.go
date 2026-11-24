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
package handler
