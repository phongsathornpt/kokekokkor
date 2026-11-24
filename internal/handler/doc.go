// Package handler documents the clean-architecture edge for the gateway:
//
//	router (route tree) -> handler (protocol/admin/oauth) ->
//	usecase (application services) -> repository (persistence contracts).
//
// Concrete services live in internal/application and internal/persistence;
// this package only wires already-built http.Handlers behind route patterns
// and auth/middleware scopes. The Fiber v3 adapter in
// internal/transport/fiberhttp fronts this same tree and stays gated behind
// KOKEKOKKOR_HTTP_ENGINE until streaming/hijack parity is proven.
package handler
