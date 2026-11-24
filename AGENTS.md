# AGENTS.md

Welcome to the **kokekokkor** codebase. This document serves as the authoritative operational guide for AI agents and engineering assistants working on this repository.

---

## 1. Project Overview & Core Philosophy

`kokekokkor` is an LLM gateway and reverse proxy written in Go 1.27. It provides transparent proxying, model routing, ordered fallbacks, and cross-protocol translation across OpenAI, Anthropic, and Google Gemini.

### Key Architectural Tenets

1. **Transparent Native Fast-Path**: Same-protocol traffic (e.g., OpenAI-to-OpenAI) must bypass the canonical semantic layer entirely when no model rewriting or header modification requires it. No JSON decoding, no buffering, zero overhead.
2. **Canonical Intermediate Representation (IR)**: Cross-protocol traffic enters an explicit canonical domain model (`internal/domain/llm`). Translations must convert wire protocols to canonical IR and back.
3. **Deliberate Strict Boundaries**: **Never silently drop or approximate unsupported cross-protocol features.** If a feature or parameter cannot be mapped losslessly to the target provider, return an explicit `CompatibilityError` wrapping `ErrUnsupported` (both in `internal/handler`).
4. **Pre-Commit Fallback & Non-Duplication**: Model route plans contain ordered fallback targets. Pre-commit failures (network errors, retryable 5xx, or compatibility errors detected before request execution) may fall through to the next candidate. Once response bytes or headers are committed downstream, or once a non-idempotent upstream call succeeds, fallback is strictly forbidden.
5. **Zero CGO & Minimal Dependencies**: Persistence stays on pure-Go `modernc.org/sqlite` with CGO disabled. The HTTP edge is the `net/http` standard library only — do not introduce web frameworks, WebSocket libraries, or ORMs.

---

## 2. Codebase Organization

Strict flat clean architecture, one package per layer:

```text
router -> handler -> usecase -> repository -> domain/entity + domain/dto
```

```text
kokekokkor/
├── cmd/kokekokkor/               # Main executable entrypoint
├── internal/
│   ├── router/                   # Flat route tree only (Deps/New); imports handler + pkg/middleware only
│   ├── handler/                  # Thin HTTP edge, 9 dotted files (validate -> usecase -> respond only, no repository/SQL/secretbox; see handler/doc.go)
│   ├── usecase/                  # Application services (catalog/credential/oauth/proxy contracts + services); entity/dto + domain only, no net/http, no handler
│   ├── repository/               # Persistence contracts + SQLite store (catalog/credential/token/response_state); entity only
│   ├── domain/                   # Pure business domain (zero transport/app imports)
│   │   ├── dto/                  # Application DTOs + converters (ExchangeRequest, TokenSet, UpstreamRequest/Response)
│   │   ├── entity/               # Alias-only re-exports over catalog/provider/credential/oauth/llm/responsestate
│   │   ├── catalog/              # Provider and model route domain objects
│   │   ├── credential/           # Credential references & kinds
│   │   ├── llm/                  # Canonical LLM IR (Request, Response, StreamEvent, Blocks)
│   │   ├── oauth/                # OAuth tokens and provider profiles
│   │   ├── provider/             # Target, Protocol, and Auth definitions
│   │   └── responsestate/        # Response state & conversation transcript models
│   ├── archtest/                 # Parser-based layering guard (TestFlatCleanArch); run via go test
│   ├── bootstrap/                # App wiring; uses flatrouter alias (routing.Table var is named router)
│   ├── config/                   # Configuration parsing (env vars & JSON payloads)
│   ├── security/secretbox/       # AES-GCM 256 credential envelope encryption
├── pkg/
│   ├── middleware/               # Shared HTTP middleware (auth, request ID, logging, writer)
│   └── utils/                    # Shared transport-neutral helpers (apikey, request)
```

---

## 3. Invariants & Guardrails for Code Changes

When implementing features or refactoring, strictly maintain the following invariants:

### 3.1. Routing & Fallbacks
- Routing is lock-free for reads: `routing.Table` uses `sync/atomic.Pointer[snapshot]`. Never introduce locking on the `Resolve` read path.
- The flat route tree lives in `internal/router` (`flatrouter.New(flatrouter.Deps{...})`; the `flatrouter` alias is required because bootstrap holds a `routing.Table` variable named `router`).
- Upstream attempts must respect the fallback policy:
  - Allowed: Pre-request compatibility rejection, connection refused, timeouts before upstream response, retryable 5xx status codes when `allowFallback == true`.
  - Disallowed: Once the first response byte or header has been written to the client `http.ResponseWriter`, fallback is prohibited. Wrap post-commit errors with `translation.WrapResponse(err)`.

### 3.2. Translation & Compatibility
- Respect the canonical types in `internal/domain/llm`.
- Reject unsupported features early in `internal/handler/translate.handler.go` (the pure canonical-IR mapping slice, plus the compatibility gate each protocol handler runs before dispatch). Do not fabricate or mock missing fields (e.g. provider-specific continuation tokens, remote image downloads, opaque thinking signatures).
- Bounded memory buffers: Stream buffering (e.g., refusal buffering via `stream_options.buffer_refusals`) must be bounded (maximum 8 MiB / 8,192 canonical events). Never allow unbounded buffers.

### 3.3. Security & Persistence
- Credentials stored in SQLite must be sealed using `secretbox.Keyring.Seal`.
- Additional Authenticated Data (AAD) must bind ciphertext to `(ProviderID, CredentialKind, KeyVersion)`.
- The admin interface in `internal/handler/admin.handler.go` must preserve CSRF protection, secure cookie sessions, and HTTP security headers (`Content-Security-Policy`, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`). Never display raw secret keys in the UI.

### 3.4. Concurrency & Pure Go Constraints
- All WebSocket code (RFC 6455 handshake, framing, control frames) lives in `internal/handler/wire.handler.go` and is pure Go. Do not import external WebSocket libraries.
- All SQLite access runs through `modernc.org/sqlite`. Keep CGO disabled.
- The HTTP edge is `net/http` only: `internal/router` mounts the flat route tree and `internal/handler.NewServer` sets listener timeouts. No third-party HTTP framework sits in front of it.
- Concurrency must pass `go test -race ./...` without data races.

### 3.5. Flat Clean-Architecture Boundaries
- Flow is strictly `router -> handler -> usecase -> repository -> domain/entity + domain/dto`; concrete services stay in `internal/usecase` / `internal/repository`; wire codecs + runtime stay in `internal/handler`.
- Handler is thin by rule: validate the incoming request (wire decode, auth scope, bounded limits, compatibility check), send a `domain/dto` payload to `usecase`, then write the usecase result as the HTTP response only. Handler must not touch `repository`, `database/sql`, `modernc.org/sqlite`, or `secretbox` (archtest fails the build on violation); all persistence and sealing stay in `usecase`/`repository`.
- Gateway delegation: protocol handlers own route resolution, native fast-path proxy, SSE/stream framing, and pre-commit fallback iteration; cross-protocol buffered attempts delegate the single translate -> upstream -> translate-back step to `usecase.GatewayService.ExecuteAttempt` via `handler.GatewayServiceExecutor` (translator/upstream/state adapters in `routing.handler.go`).
- Application DTOs live only in `internal/domain/dto`; usecases and entities must not declare new DTO structs or `json:`/`form:`/`query:` tags. Pure business objects are re-exported (alias-only) from `internal/domain/entity`.
- `internal/archtest.TestFlatCleanArch` enforces this with a parser-based import/tag guard. New flat-layer files must keep it green; do not widen its allow-lists to make code fit.

### 3.6. Handler Constructor & Dispatch Style

- **One constructor per handler:** each handler type exposes exactly one exported `New` constructor. Optional dependencies fold into its parameter list (variadic or explicit params, e.g. `NewOpenAIHandler(router, forwarder, realtime, translators...)`, `New(logger, client, store...)`). Twin constructors (`New`/`NewWith...`, `New`/`NewWithOptions`, exported/unexported pairs like `NewManageable`/`newManageableHandler`) are forbidden. `WithGateway` stays as the only chained option.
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
| **Module Hygiene** | `make modcheck` or `go mod tidy -diff && go mod verify` | Ensures no unexpected module drift |
| **Fuzz Smoke Pass** | `make fuzz` or CI fuzz command | Runs 10s fuzz seeds on wire decoders |
| **Build Binary** | `make build` | Builds `bin/kokekokkor` |
| **Live Reload** | `make dev` or `air -c .air.toml` | Rebuilds into `./tmp/kokekokkor` on non-test Go/template edits |

### Fuzz Smoke Commands
- `go test ./internal/handler -run='^$' -fuzz='^FuzzDecode$' -fuzztime=10s`
- `go test ./internal/handler -run='^$' -fuzz='^FuzzDecodeChatRequest$' -fuzztime=10s`
- `go test ./internal/handler -run='^$' -fuzz='^FuzzDecodeMessagesRequest$' -fuzztime=10s`
- `go test ./internal/handler -run='^$' -fuzz='^FuzzDecodeGenerateContentRequest$' -fuzztime=10s`

### Stack Pins
- `go 1.27`, `modernc.org/sqlite v1.58.0` (CGO-disabled), admin CDN: `@tailwindcss/browser@4.1.18` + `htmx.org@4.0.2` (pinned with SRI hash in `internal/handler/admin.handler.go`).

---

## 5. Coding Standards & Conventions

- **Standard Library First**: Utilize standard library packages (`net/http`, `crypto/aes`, `crypto/cipher`, `log/slog`, `sync/atomic`). `net/http` stays out of `internal/usecase` / `internal/repository`; the HTTP edge is `net/http` with no framework layer.
- **DTO Ownership**: Application contracts in `internal/domain/dto` (with converters like `ToDomainProvider`); provider wire payloads in `handler` wire codecs; `internal/domain/entity` is alias-only. Never add transport tags outside `domain/dto` and wire codecs.
- **Structured Logging**: Use `log/slog` for structured logging. Never use `fmt.Println` or standard `log` for runtime application logs.
- **Error Wrapping**: Always wrap errors with `%w` where contextual information aids debugging (`fmt.Errorf("do something: %w", err)`). Use sentinel errors (`ErrUnsupported`, `ErrNoRoute`) with `errors.Is`.
