# kokekokkor

A high-performance LLM gateway written in Go 1.27. Native protocol traffic stays transparent whenever possible; cross-provider traffic enters an explicit canonical semantic layer only when protocols differ.

See [COMPATIBILITY.md](COMPATIBILITY.md) for the current cross-protocol support matrix and deliberate strict boundaries.

## Implemented surface

kokekokkor currently includes:

- OpenAI-compatible `/v1/*` transparent reverse proxy
- Anthropic Messages and token-counting passthrough
- Gemini `/v1beta/*` passthrough, including native SSE and model-path routing
- multiple providers, model aliases, ordered fallback, and immutable routing snapshots
- buffered and streaming OpenAI Chat Completions <-> Anthropic Messages translation
- buffered and streaming OpenAI Chat Completions <-> Gemini `generateContent` translation
- buffered and streaming Anthropic Messages <-> Gemini translation for the portable subset
- buffered and streaming OpenAI Responses -> Anthropic/Gemini translation
- gateway-hosted translated Responses storage, `previous_response_id` continuation, conversation resources, background execution, retrieval/deletion, and cancellation for the portable transcript subset
- structured JSON Schema output mapping
- tool calls/results, parallel-tool policy where representable, portable documents, and tool-error mapping where representable
- reasoning effort controls and provider reasoning summaries into OpenAI Responses
- buffered refusal/content-block output mapped to OpenAI Responses refusal parts
- opt-in exact streamed refusal mapping via `stream_options.buffer_refusals`
- canonical stream failures mapped to OpenAI Responses `response.failed`
- buffered bare OpenAI Responses `web_search` mapped to Gemini Google Search with portable search-call and URL-citation output
- bounded exact-refusal buffering (8 MiB / 8,192 canonical events)
- OpenAI-compatible Realtime WebSocket passthrough with routing, aliases, auth replacement, and fallback before upgrade
- translated OpenAI Realtime -> Gemini Live sessions for portable text, function tools, and raw PCM16 audio
- provider API-key auth plus OAuth/PKCE profiles with refreshable persisted credentials
- encrypted SQLite credential persistence with key rotation support
- SQLite-backed provider/routing catalog management
- HTMX admin UI with authenticated sessions, CSRF protection, provider CRUD, route edits, credential controls, and OAuth connect/disconnect
- request correlation IDs, structured access logs, liveness/readiness endpoints, and graceful shutdown

Unsupported cross-protocol semantics fail explicitly rather than being silently discarded. Cross-protocol support is treated as complete when a semantic is either losslessly mapped or deliberately rejected. Translated Responses state is gateway-hosted for portable transcript state; opaque provider continuation material, provider-local files, provider UI payloads, and incompatible Realtime controls remain native-passthrough territory.

## API reference

[docs/openapi.yaml](docs/openapi.yaml) is an OpenAPI 3.1 description of the whole listener. It separates two kinds of contract:

- **The gateway's own surface** — `/health/*`, `/oauth/*`, `/admin/*` — specified in full, including the session cookie, CSRF token, form fields and status codes each mutation can return.
- **The protocol facades** — `/v1/*`, `/v1beta/*` — documented as transparent pass-through. Their bodies belong to the upstream provider, so the spec records the routing, authentication and pre-flight rejection behaviour the gateway adds rather than the vendor payloads themselves.

Because the facades are transparent, the three error envelopes differ on purpose: an OpenAI SDK must receive the OpenAI shape, an Anthropic SDK the Anthropic shape. Making them uniform would break drop-in compatibility.

The listener is server-to-server: it emits no `Access-Control-Allow-*` headers and does not answer `OPTIONS` preflight requests, so a browser page served from another origin cannot call it directly. That is deliberate — the gateway authenticates with a long-lived bearer key, and permissive CORS would let any page in a browser that holds the key spend it. If a browser origin really is needed, terminate CORS in a reverse proxy in front of the gateway for that one allow-listed origin.

```bash
make api-lint   # validate the spec (Redocly, via npx)
make api-docs   # render docs/api.html
```

The spec also carries an `x-known-gaps` extension listing contract defects found while writing it, such as non-POST `/v1/messages` falling through to the OpenAI façade instead of returning 405, alongside behaviours that are deliberate and will not change (for example `no-cors-headers`).

## Quick start

OpenAI-compatible upstream:

```bash
export KOKEKOKKOR_OPENAI_BASE_URL=https://api.openai.com
export KOKEKOKKOR_OPENAI_API_KEY=your-upstream-key
export KOKEKOKKOR_API_KEY=your-local-gateway-key

go run ./cmd/kokekokkor
```

Point an OpenAI-compatible client at `http://localhost:8080/v1` and use `KOKEKOKKOR_API_KEY` as the client-facing bearer token.

Anthropic and Gemini can be enabled alongside OpenAI-compatible providers:

```bash
export KOKEKOKKOR_ANTHROPIC_BASE_URL=https://api.anthropic.com
export KOKEKOKKOR_ANTHROPIC_API_KEY=your-anthropic-key

export KOKEKOKKOR_GEMINI_BASE_URL=https://generativelanguage.googleapis.com
export KOKEKOKKOR_GEMINI_API_KEY=your-gemini-key
```

Native traffic keeps its native protocol and streaming format. Gateway credentials are stripped and replaced with the selected upstream provider credential before forwarding.

## Multi-provider routing

Configure OpenAI-compatible providers with `KOKEKOKKOR_PROVIDERS_JSON` and route client-visible model names with `KOKEKOKKOR_MODEL_ROUTES_JSON`:

```bash
export KOKEKOKKOR_PROVIDERS_JSON='[
  {"id":"openai-primary","base_url":"https://api.openai.com","api_key":"openai-key"},
  {"id":"openai-backup","base_url":"https://backup.example.com","api_key":"backup-key"}
]'
export KOKEKOKKOR_DEFAULT_PROVIDER_ID=openai-primary

export KOKEKOKKOR_MODEL_ROUTES_JSON='{
  "portable":[
    {"provider":"anthropic","model":"claude-upstream"},
    {"provider":"gemini","model":"gemini-upstream"},
    {"provider":"openai-backup","model":"gpt-upstream"}
  ]
}'
```

A route is an ordered attempt plan. Same-protocol attempts remain transparent. Cross-protocol attempts are decoded, compatibility-checked, translated, and re-encoded. Compatibility failures detected before an upstream request may fall through to the next target. Retryable transport/status failures may also fall through before downstream bytes are committed.

Once response bytes have been committed, the selected attempt is final. The gateway does not replay a partially delivered generation.

## Cross-protocol streaming

Translated HTTP streams share a canonical event pipeline:

```text
upstream SSE
  -> provider SSE decoder
  -> canonical StreamEvent
  -> compatibility policy
  -> target-protocol SSE encoder
  -> downstream client
```

Portable text, tool-call lifecycle, usage, finish reasons, and supported reasoning summaries remain incremental. Provider-specific opaque continuation state is not fabricated across protocols.

OpenAI Realtime keeps native OpenAI-compatible WebSocket traffic transparent. When an OpenAI Realtime route targets Gemini, kokekokkor instead uses a bounded bidirectional WebSocket bridge through a canonical realtime session model. The portable subset currently covers text, function tools, and raw 16-bit PCM audio. Controls without an exact Gemini Live equivalent, including `response.cancel`, remain explicit compatibility errors rather than mutating conversation history to imitate cancellation.

## Persistence, admin, and credentials

Set `KOKEKOKKOR_DATABASE_DSN` to enable SQLite-backed runtime catalog persistence. On first boot an empty database is seeded once from the environment catalog; on later boots the persisted catalog is authoritative and environment catalog variables are ignored. When both exist and disagree, the gateway logs which providers, defaults, and routes differ and keeps serving the persisted snapshot. Clearing or restoring an environment value does not overwrite runtime edits made through the admin API. Encrypted provider credentials require both:

```text
KOKEKOKKOR_CREDENTIAL_KEYS_JSON
KOKEKOKKOR_CREDENTIAL_ACTIVE_KEY_VERSION
```

Credential keys are versioned 32-byte values encoded as base64. Existing encrypted credentials can remain readable while the active version changes, allowing rotation without storing plaintext provider secrets.

The admin surface is enabled by default with a default password of `admin` (or `KOKEKOKKOR_ADMIN_PASSWORD` / `KOKEKOKKOR_API_KEY` when configured). It can be disabled by setting `KOKEKOKKOR_ADMIN_ENABLED=false`. Navigating to `/` redirects to `/admin`. The browser session uses CSRF protection and does not render stored secret values.

## OAuth

OAuth uses authorization-code + PKCE and persisted token sets. Configure the public callback base URL and one or more profiles:

```text
KOKEKOKKOR_OAUTH_PUBLIC_BASE_URL
KOKEKOKKOR_OAUTH_PROFILES_JSON
```

`KOKEKOKKOR_OAUTH_GEMINI_CLIENT_ID` remains available as a backward-compatible Gemini shorthand. Generic profiles may provide explicit authorization/token endpoints, scopes, and authorization parameters. Refreshed access tokens are persisted and used for native and translated provider calls; configured API keys remain the fallback when no OAuth token is available.

## Core configuration

| Variable | Default | Description |
| --- | --- | --- |
| `KOKEKOKKOR_ADDR` | `:8080` | HTTP listen address |
| `KOKEKOKKOR_API_KEY` | empty | Optional client-facing gateway key |
| `KOKEKOKKOR_DATABASE_DSN` | empty | Optional SQLite persistence DSN |
| `KOKEKOKKOR_PROVIDERS_JSON` | empty | OpenAI-compatible provider catalog |
| `KOKEKOKKOR_DEFAULT_PROVIDER_ID` | empty | Default OpenAI-compatible provider |
| `KOKEKOKKOR_MODEL_ROUTES_JSON` | `{}` | Model aliases and ordered attempt plans |
| `KOKEKOKKOR_OPENAI_BASE_URL` | empty | Legacy single OpenAI-compatible upstream |
| `KOKEKOKKOR_OPENAI_API_KEY` | empty | Legacy single OpenAI-compatible key |
| `KOKEKOKKOR_ANTHROPIC_PROVIDER_ID` | `anthropic` | Anthropic provider ID |
| `KOKEKOKKOR_ANTHROPIC_BASE_URL` | empty | Anthropic upstream URL |
| `KOKEKOKKOR_ANTHROPIC_API_KEY` | empty | Anthropic upstream key |
| `KOKEKOKKOR_ANTHROPIC_VERSION` | `2023-06-01` | Added when the client omits `anthropic-version` |
| `KOKEKOKKOR_GEMINI_PROVIDER_ID` | `gemini` | Gemini provider ID |
| `KOKEKOKKOR_GEMINI_BASE_URL` | empty | Gemini upstream URL |
| `KOKEKOKKOR_GEMINI_API_KEY` | empty | Gemini upstream key |
| `KOKEKOKKOR_ADMIN_ENABLED` | `true` | Enable or disable the admin dashboard |
| `KOKEKOKKOR_ADMIN_PASSWORD` | `admin` (or gateway API key) | Admin login password |
| `KOKEKOKKOR_OAUTH_PUBLIC_BASE_URL` | empty | Public base URL used for OAuth callbacks |
| `KOKEKOKKOR_OAUTH_PROFILES_JSON` | empty | OAuth profile definitions |
| `KOKEKOKKOR_CREDENTIAL_KEYS_JSON` | empty | Versioned base64 encryption keys |
| `KOKEKOKKOR_CREDENTIAL_ACTIVE_KEY_VERSION` | empty | Active credential encryption key version |

Provider IDs must be unique across protocols. `/health/live` reflects process liveness. `/health/ready` succeeds when the runtime has at least one usable protocol default or exact model route.

## Development

```bash
make dev
make test
make race
make fuzz
make vet
make build
```
`make dev` starts Air live reload (`air -c .air.toml`): edit any non-test Go file and the gateway rebuilds into `./tmp/kokekokkor` and restarts with `SIGINT`, honoring graceful shutdown. Test files are excluded from rebuilds; run `make test` separately. Since `config.Load()` reads process env only, export variables first (e.g. `set -a; source .env; set +a; make dev`). With no `KOKEKOKKOR_DATABASE_DSN` the catalog is in-memory and admin edits reset on each rebuild; point it at a file (e.g. `dev.db`, gitignored via `dev*.db`) to keep catalog edits across reloads.

The checked-in `.env` binds `127.0.0.1` and leaves OAuth off. Both are deliberate:
the built-in fallback admin password (`admin`) is refused when the listen
address is reachable from other hosts, and enabling OAuth also requires a real
client (`KOKEKOKKOR_OAUTH_GEMINI_CLIENT_ID` or `KOKEKOKKOR_OAUTH_PROFILES_JSON`)
plus credential encryption keys. Set `KOKEKOKKOR_ADMIN_PASSWORD` (or
`KOKEKOKKOR_API_KEY`) before binding any other address.

`make fuzz` runs each protocol request decoder fuzz target for 10 seconds by default; override with `FUZZ_TIME=30s make fuzz` for a longer local pass. CI enforces `gofmt`, `go vet ./...`, `go test -race ./...`, a short mutation-based fuzz smoke pass, and `go build ./...` on pull requests.

## Architecture

Strict flat clean architecture (one package per layer):

```text
router -> handler -> usecase -> repository -> domain/entity + domain/dto
```

`internal/router` owns only the HTTP route tree (`Deps`/`New`, stdlib
`net/http` mux behind `pkg/middleware` auth/correlation/logging).
`internal/handler` owns the thin wire edge as a single package in 9 dotted files (validate -> usecase -> respond only, no repository/SQL/secretbox; see `handler/doc.go`):
`openai/anthropic/gemini/health/translate/runtime/routing/admin/wire.handler.go`, pure translation
(`translate_*`, net/http-free), runtime orchestration (`runtime_*`), routing/upstream/
forward helpers, native proxies, admin/OAuth/server/auth surfaces, and shared
wire/transport (SSE/wireutil/WS/realtime bridge). `internal/usecase` owns application services
(`CatalogService`, `CredentialService`, `OAuthService`, token resolver,
OAuth memory store) on `entity`/`dto` types only. `internal/repository`
owns persistence contracts (`Catalog`, `Credential`, `Token`,
`ResponseState`) plus the SQLite store on `entity` types. `internal/domain/dto` owns application DTOs and converters
(`ExchangeRequest`, `TokenSet`, `UpstreamRequest/Response`);
`internal/domain/entity` is alias-only over the pure domain packages.
`internal/archtest.TestFlatCleanArch` enforces the layering with a
parser-based import/tag guard; keep its allow-lists narrow rather than widening them to fit new code.

```text
client
  -> stdlib net/http (listener timeouts + route tree) / WebSocket transport
  -> router route tree (gateway auth, request correlation, access logging)
  -> protocol handler
  -> immutable routing plan
       same protocol
         -> transparent reverse proxy
       different HTTP protocol
         -> decode wire request
         -> canonical semantic IR
         -> compatibility policy
         -> encode upstream request
         -> upstream HTTP
              non-stream -> buffered response translation
              stream     -> provider SSE -> StreamEvent -> target SSE
       OpenAI Realtime -> Gemini Live
         -> canonical realtime controls / stream events
         -> bounded bidirectional WebSocket bridge
  -> client
```

Native passthrough is the fidelity path. Cross-protocol translation is
intentionally conservative: exact semantics are preserved where a real
mapping exists, and everything else is rejected rather than approximated
invisibly.

The HTTP edge is the Go standard library `net/http` only: `internal/router`
mounts the flat route tree, and `internal/handler.NewServer` sets the
listener timeouts. The admin dashboard pins
`@tailwindcss/browser@4.1.18` and `htmx.org@4.0.2` via CDN with an SRI
hash; `make dev` (`air -c .air.toml`) rebuilds into `./tmp/kokekokkor`.
