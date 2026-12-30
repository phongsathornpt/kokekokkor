# AGENTS.md

Welcome to the **kokekokkor** codebase. This document serves as the authoritative operational guide for AI agents and engineering assistants working on this repository.

---

## 1. Project Overview & Core Philosophy

`kokekokkor` is an LLM gateway and reverse proxy written in Go 1.27. It provides transparent proxying, model routing, ordered fallbacks, and cross-protocol translation across OpenAI, Anthropic, and Google Gemini.

### Key Architectural Tenets

1. **Transparent Native Fast-Path**: Same-protocol traffic (e.g., OpenAI-to-OpenAI) must bypass the canonical semantic layer entirely when no model rewriting or header modification requires it. No JSON decoding, no buffering, zero overhead.
2. **Canonical Intermediate Representation (IR)**: Cross-protocol traffic enters an explicit canonical domain model (`internal/domain/llm`). Translations must convert wire protocols to canonical IR and back.
3. **Deliberate Strict Boundaries**: **Never silently drop or approximate unsupported cross-protocol features.** If a feature or parameter cannot be mapped losslessly to the target provider, return an explicit `llm.CompatibilityError` wrapping `llm.ErrUnsupported` (both in `internal/domain/llm`).
4. **Pre-Commit Fallback & Non-Duplication**: Model route plans contain ordered fallback targets. Pre-commit failures (network errors, retryable upstream statuses in `provider.RetryableStatus` — 429, 500, 502, 503, 504, 529 — or compatibility errors detected before request execution) may fall through to the next candidate. Once response bytes or headers are committed downstream, or once a non-idempotent upstream call succeeds, fallback is strictly forbidden.
5. **Zero CGO & Minimal Dependencies**: Runtime persistence stays on pure-Go `modernc.org/sqlite` without CGO (`playwright-go` is test-only in `test/e2e`). The HTTP edge is the `net/http` standard library only — do not introduce web frameworks, WebSocket libraries, or ORMs.

---

## 2. Codebase Organization

Strict flat clean architecture, one package per layer:

```text
router -> handler -> usecase -> repository -> domain/entity + domain/dto
```

```text
kokekokkor/
├── cmd/kokekokkor/               # Main executable entrypoint
├── docs/                         # OpenAPI 3.1 contract (`openapi.yaml`) and Redocly config (`redocly.yaml`)
├── internal/
│   ├── router/                   # Flat route tree only (Deps/New); imports handler + pkg/middleware only
│   ├── handler/                  # Thin HTTP edge: dotted files per surface/concern; admin split by feature (see handler/doc.go)
│   ├── web/                      # Admin UI: model (view models), assets, shared primitives/icons, layout+nav, features/*, composition root
│   ├── translate/                # Pure canonical IR mapping between protocol dialects (domain/llm only, net/http-free)
│   ├── usecase/                  # Application services (catalog/credential/oauth/gateway/response-state contracts + services); domain + dto/entity only, no net/http, no handler
│   ├── repository/               # Persistence contracts + SQLite store (catalog/credential/token/response_state); domain models + secretbox, no net/http/usecase/handler
│   ├── domain/                   # Pure business domain (zero transport/app imports)
│   │   ├── dto/                  # Application DTOs (`ExchangeRequest`, `UpstreamRequest`/`Response`, `GatewayAttempt`/`Result`, `BackgroundResponseState`, `ProfileOptions`)
│   │   ├── entity/               # Alias-only re-exports over catalog/provider/credential/oauth/llm/responsestate
│   │   ├── catalog/              # Provider and model route domain objects
│   │   ├── credential/           # Credential references & kinds
│   │   ├── llm/                  # Canonical LLM IR (Request, Response, StreamEvent, Blocks)
│   │   ├── oauth/                # OAuth tokens and provider profiles
│   │   ├── provider/             # Target, Protocol, Auth, and lock-free routing Table
│   │   └── responsestate/        # Response state & conversation transcript models + clone helpers
│   ├── archtest/                 # Parser-based layering guard (TestFlatCleanArch); run via go test
│   ├── bootstrap/                # App wiring; uses flatrouter alias (*provider.Table var is named router)
│   ├── config/                   # Configuration parsing (env vars & JSON payloads)
│   ├── security/secretbox/       # AES-GCM 256 credential envelope encryption
├── pkg/
│   └── middleware/               # Shared HTTP plumbing (auth, request ID, logging, writer; may not import handler/usecase/repository)
├── test/
│   └── e2e/                      # End-to-end persistence, URL, and Playwright browser tests
```

---

## 3. Invariants & Guardrails for Code Changes

When implementing features or refactoring, strictly maintain the following invariants:

### 3.1. Routing & Fallbacks
- Routing is lock-free for reads: `provider.Table` (`internal/domain/provider`) uses `sync/atomic.Pointer[snapshot]`. Never introduce locking on the `Resolve` read path.
- The flat route tree lives in `internal/router` (`flatrouter.New(flatrouter.Deps{...})`; the `flatrouter` alias is required because bootstrap holds a `*provider.Table` variable named `router`).
- Upstream attempts must respect the fallback policy:
  - Allowed: Pre-request compatibility rejection, connection refused, timeouts before upstream response, retryable upstream status codes (`provider.RetryableStatus`: 429, 500, 502, 503, 504, 529) when `allowFallback == true`.
  - Disallowed: Once the first response byte or header has been written to the client `http.ResponseWriter`, fallback is prohibited. Wrap post-commit errors with `llm.WrapResponse(err)`.

### 3.2. Translation & Compatibility
- Respect the canonical types in `internal/domain/llm`.
- Reject unsupported features early in `internal/translate` (the pure canonical-IR mapping slice), plus the compatibility gate each protocol handler runs before dispatch. Do not fabricate or mock missing fields (e.g. provider-specific continuation tokens, remote image downloads, opaque thinking signatures).
- Bounded memory buffers: Stream buffering (e.g., refusal buffering via `stream_options.buffer_refusals`) must be bounded (maximum 8 MiB / 8,192 canonical events). Never allow unbounded buffers.

### 3.3. Security & Persistence
- Credentials stored in SQLite must be sealed using `secretbox.Keyring.Seal`.
- Additional Authenticated Data (AAD) must bind ciphertext to `(ProviderID, Kind, KeyVersion)` (`credential.Ref` + active key version).
- The admin interface (`internal/handler/admin.auth.handler.go` + `internal/web`) must preserve CSRF protection, secure cookie sessions, and HTTP security headers (`Content-Security-Policy`, `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`). Never display raw secret keys in the UI.

### 3.4. Concurrency & Pure Go Constraints
- All WebSocket code (RFC 6455 handshake, framing, control frames) lives in `internal/handler/wire.handler.go` and is pure Go. Do not import external WebSocket libraries.
- All SQLite access runs through `modernc.org/sqlite`. Keep CGO disabled.
- The HTTP edge is `net/http` only: `internal/router` mounts the flat route tree and `internal/handler.NewServer` sets listener timeouts. No third-party HTTP framework sits in front of it.
- Concurrency must pass `go test -race ./...` without data races.

### 3.5. Flat Clean-Architecture Boundaries
- Flow is strictly `router -> handler -> usecase -> repository -> domain/entity + domain/dto`; concrete services stay in `internal/usecase` / `internal/repository`; wire codecs + runtime stay in `internal/handler`; canonical IR mapping stays in `internal/translate` (leaf: `internal/domain/llm` plus stdlib only, no `net/http`).
- Handler is thin by rule: validate the incoming request (wire decode, auth scope, bounded limits, compatibility check), send a `domain/dto` payload to `usecase`, then write the usecase result as the HTTP response only. Handler must not touch `repository`, `database/sql`, `modernc.org/sqlite`, or `secretbox` (archtest fails the build on violation); all persistence and sealing stay in `usecase`/`repository`. Stored-response persistence follows the same rule: the runtime holds a `usecase.ResponseStateService`, never the `responsestate.Store` behind it (archtest rejects a `responsestate.Store` reference in `internal/handler`; the `responsestate` data types, retention constants, and `ErrNotFound` stay importable because the handler builds the payload).
- Gateway delegation: protocol handlers own route resolution, native fast-path proxy, SSE/stream framing, and pre-commit fallback iteration; cross-protocol buffered attempts delegate the single translate -> upstream -> translate-back step to `usecase.GatewayService.ExecuteAttempt` via `handler.GatewayServiceExecutor` (translator/upstream/state adapters in `routing.handler.go`).
- Application DTOs live only in `internal/domain/dto`; usecases and entities must not declare new DTO structs or `json:`/`form:`/`query:` tags. Pure business objects are re-exported (alias-only) from `internal/domain/entity`.
- **No data-only structs outside the domain layer**: `internal/usecase` and `internal/repository` must declare zero method-less structs. Data shapes belong in `internal/domain/dto` or the owning `internal/domain/<area>` package. Exempt, each for a concrete reason: structs with receiver methods (Go requires a method to be declared in its receiver type's package, so they cannot move); consumer-side interfaces (they carry `net/http` types the domain layer may not import); `internal/handler` wire codecs and `internal/web/model` HTML view models (per §5, provider wire payloads stay in handler wire codecs); `internal/config` (parsing only — the config *shapes* live in `internal/domain/config` with `Config.Validate()`, and `internal/config` re-exports them as type aliases beside its env loaders); `internal/router.Deps` (wiring node that carries `net/http` handlers).
- `internal/archtest.TestFlatCleanArch` enforces package-level forbidden-import rules (`mustNotImport` and `handlerNoPersistence`), AST struct-tag checks across `internal/usecase` and `internal/domain/entity`, the no-data-only-struct rule for `internal/usecase` + `internal/repository`, and the no-store-handle rule (no `responsestate.Store` selector may appear in `internal/handler`). `internal/archtest.TestWebFeatureBoundaries` enforces the admin UI graph: `internal/web/model` is a pure leaf, `shared` has no model/layout/feature imports, `layout` may import only model+shared, `internal/web/features/*` may import only model+shared (never another feature, layout, or handler), and the root `internal/web` is the composition root. New flat-layer or UI files must keep these green; do not weaken those checks to make code fit. (The dotted-file grouping is an `internal/handler/doc.go` convention not checked per-file by `archtest`; `internal/translate` and `pkg/middleware` forbidden-import rules *are* checked) `internal/domain/responsestate`'s `json:` tags are intentional persistence encoding and are not scanned by the tag check.
- Admin UI view models live in `internal/web/model` (per-feature structs + shared `Chrome`); `internal/web/features/*` are presentation-only, take model contracts, and never import handler/domain/net/http. Handler builds per-feature data (`buildOverviewData`, `buildProvidersData`, `buildRoutesData`, `buildMITMData`, `buildDiagnosticsData`) and renders through the root `internal/web` composition root. Shared primitives/icons live in `internal/web/shared`; styling is Tailwind utility classes in `*.templ` with the vendored browser runtime (no CSS build step). Do not reintroduce `html/template` files under `internal/handler`.

### 3.6. Handler Constructor & Dispatch Style

- **One constructor per handler:** each handler type exposes exactly one exported `New` constructor. Optional dependencies fold into its parameter list (variadic or explicit params, e.g. `NewOpenAIHandler(router, forwarder, realtime, translators...)`, `New(logger, client, store...)`). Twin constructors (`New`/`NewWith...`, `New`/`NewWithOptions`, exported/unexported pairs like `NewManageable`/`newManageableHandler`) are forbidden. `WithGateway` stays as the only chained option. (Existing exception: `handler.NewWithLogger` in `internal/handler/admin.oauth.handler.go` constructs the OAuth callback handler.)
- **Dispatch shape:** protocol handlers follow `ServeHTTP` -> `serveUpstreamAttempts` -> `serveNativeAttempt` plus per-upstream `serveXxxAttempt` helpers split into `Stream`/`Buffered` pairs. `serveNativeAttempt` reports `(done, err)`: `done=true` means the response was committed; `err` is always a pre-commit failure (`Forwarder.ServeHTTPTo` returns nil once headers commit).
- **Scope:** applies to `internal/handler` protocol surfaces (OpenAI, Anthropic, Gemini), `Runtime`, and admin handlers. Encoder/proxy/adapter helpers (`New*Encoder`, `New*Proxy*`, `NewTransport`, `NewConn`) are not handler constructors and are out of scope.

---

## 4. Development & Verification Workflow

Agents must run verification commands after every modification:

### Commands

| Task | Command | Description |
| :--- | :--- | :--- |
| **Run Tests** | `make test` or `go test ./...` | Runs unit + arch-guard + e2e suite in `test/e2e` |
| **Race Detection** | `make race` or `go test -race ./...` | Verifies concurrency safety |
| **Code Formatting** | `gofmt -w .` | Enforces standard Go formatting |
| **Static Analysis** | `make vet` or `go vet ./...` | Enforces compiler and vet checks |
| **Lint** | `make lint` | Runs staticcheck (`staticcheck.conf` at repo root; pinned via `go run`) |
| **Module Hygiene** | `make modcheck` or `go mod tidy -diff && go mod verify` | Ensures no unexpected module drift |
| **Fuzz Smoke Pass** | `make fuzz` or CI fuzz command | Runs 10s fuzz seeds on wire decoders |
| **Lint OpenAPI Spec** | `make api-lint` | Validates `docs/openapi.yaml` with Redocly CLI (`docs/redocly.yaml`) |
| **Build API Docs** | `make api-docs` | Builds `docs/api.html` (gitignored) from `docs/openapi.yaml` |
| **Build Binary** | `make build` | Builds `bin/kokekokkor` |
| **Generate templ UI** | `make templ` | Regenerates `internal/web/**/*_templ.go` from `*.templ` (templ v0.3.1070); generated files are gitignored and the make build/test targets run this prerequisite automatically. Direct `go test`/`go build` requires running `make templ` first on a fresh checkout. |
| **Live Reload** | `make dev` or `air -c .air.toml` | Rebuilds into `./tmp/kokekokkor` on non-test Go/`.templ` edits |

### Fuzz Smoke Commands
- `go test ./internal/handler -run='^$' -fuzz='^FuzzDecode$' -fuzztime=10s`
- `go test ./internal/handler -run='^$' -fuzz='^FuzzDecodeChatRequest$' -fuzztime=10s`
- `go test ./internal/handler -run='^$' -fuzz='^FuzzDecodeMessagesRequest$' -fuzztime=10s`
- `go test ./internal/handler -run='^$' -fuzz='^FuzzDecodeGenerateContentRequest$' -fuzztime=10s`
- `go test ./internal/handler -run='^$' -fuzz='^FuzzDecodeResponsesRequest$' -fuzztime=10s`

### Stack Pins
- `go 1.27`, `modernc.org/sqlite v1.58.0` (CGO-disabled at runtime; `github.com/mxschmitt/playwright-go v0.6201.1` for `test/e2e`), pure-Go TUI & tray (`github.com/charmbracelet/bubbletea`, `github.com/charmbracelet/lipgloss`, `github.com/ebitengine/purego` for macOS AppKit, `github.com/godbus/dbus/v5` for Linux SNI, `golang.org/x/sys/windows` for Windows `NotifyIcon`), admin CDN: `@tailwindcss/browser@4.1.18` (no SRI) + `htmx.org@4.0.2` (pinned with SRI hash in `internal/handler/admin.handler.go`).

---

## 5. Coding Standards & Conventions

- **Standard Library First**: Utilize standard library packages (`net/http`, `crypto/aes`, `crypto/cipher`, `log/slog`, `sync/atomic`). `net/http` stays out of `internal/usecase` / `internal/repository`; the HTTP edge is `net/http` with no framework layer.
- **DTO Ownership**: Application contracts in `internal/domain/dto`; provider wire payloads in `handler` wire codecs; `internal/domain/entity` is alias-only. Never add transport tags outside `domain/dto` and wire codecs.
- **Types Live in `internal/domain`**: do not declare a struct without methods in `internal/usecase` or `internal/repository` — put it in `internal/domain/dto` or `internal/domain/<area>` (enforced by `internal/archtest.TestFlatCleanArch`). A struct *with* methods stays in its owning layer, because Go requires each method to live in its receiver type's package; `internal/handler` wire codecs and `internal/config` structs are layer-local by design (§3.5 lists every exemption and its reason).
- **Structured Logging**: Use `log/slog` for structured logging. Never use `fmt.Println` or standard `log` for runtime application logs.
- **Error Wrapping**: Always wrap errors with `%w` where contextual information aids debugging (`fmt.Errorf("do something: %w", err)`). Use sentinel errors (`llm.ErrUnsupported`, `provider.ErrNoRoute`) with `errors.Is`.
