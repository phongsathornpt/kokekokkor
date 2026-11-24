// Package handler contains thin per-surface adapters for the flat
// clean-architecture edge:
//
//	router (route tree) -> handler (protocol/admin/oauth) ->
//	usecase (application services) -> repository (persistence contracts).
//
// Concrete services live in internal/application and internal/persistence;
// this package only exposes already-built http.Handlers behind auth and
// middleware scopes.
package handler
