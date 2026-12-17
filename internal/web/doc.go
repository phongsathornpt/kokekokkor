// Package web owns the admin UI composition root: layout/shell, feature
// packages, shared primitives/icons, view models, and embedded runtime assets.
//
// Dependency graph (enforced by internal/archtest TestWebFeatureBoundaries):
//
//	internal/web/model    pure view-model leaf
//	internal/web/shared   presentational primitives, icons, mutation banners
//	internal/web/layout   shell, sidebar, topbar, mobile menu, central nav registry
//	internal/web/features one package per admin feature (model + shared only)
//	internal/web          composition root (layout + features + assets handler)
//
// internal/handler imports internal/web and internal/web/model to render pages.
// Admin styling is Tailwind utility classes rendered by the vendored browser
// runtime; there is no CSS build step. Edit UI in .templ files and run
// `make templ`.
package web
