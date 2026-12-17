<p align="center">
  <img src="docs/assets/readme/banner.svg" alt="kokekokkor — One gateway. Every model route." width="100%" />
</p>

<p align="center">
  <a href="https://github.com/phongsathornpt/kokekokkor/actions/workflows/ci.yml"><img src="https://github.com/phongsathornpt/kokekokkor/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI" /></a>
  <img src="https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white" alt="Go 1.27" />
  <img src="https://img.shields.io/badge/OpenAPI-3.1-6BA539?logo=openapiinitiative&logoColor=white" alt="OpenAPI 3.1" />
  <img src="https://img.shields.io/badge/Admin%20UI-templ%20%2B%20Catppuccin%20Mocha-89b4fa" alt="Admin UI: templ + Catppuccin Mocha" />
  <img src="https://img.shields.io/badge/License-MIT-89b4fa" alt="MIT License" />
</p>

**kokekokkor** is a transparent LLM gateway and reverse proxy written in Go. Native protocol traffic stays on a zero-overhead fast path; cross-provider traffic enters an explicit canonical intermediate representation only when protocols differ.

It speaks OpenAI, Anthropic, and Gemini on the client side, routes across multiple upstream providers with ordered fallback, manages encrypted credentials and OAuth tokens, and ships a local admin UI plus a MITM proxy for IDE tooling.

> Cross-protocol support is deliberately strict: unsupported semantics return an explicit compatibility error instead of being silently approximated. See [COMPATIBILITY.md](COMPATIBILITY.md) for the current matrix.

## Contents

- [Features](#features)
- [Quick start](#quick-start)
- [API reference](#api-reference)
- [Configuration](#configuration)
- [OAuth](#oauth)
- [MITM interception](#mitm-interception)
- [Development](#development)
- [Contributing](#contributing)
- [Security](#security)
- [License](#license)

## Features

- **Transparent native fast path** — same-protocol requests are proxied without decoding or buffering; SSE streams pass through incrementally.
- **Cross-protocol translation** — OpenAI Chat Completions / Responses, Anthropic Messages, and Gemini `generateContent` are translated buffered and streaming through the canonical IR in `internal/translate`.
- **Ordered routing and fallback** — model aliases and failover chains are resolved from an immutable, lock-free routing snapshot. Retryable statuses (`429`, `500`, `502`, `503`, `504`, `529`) and pre-commit compatibility errors may fall through; once response bytes or headers are committed, fallback is forbidden.
- **Credentials and OAuth** — SQLite-persisted provider catalogs and credentials with AES-GCM-256 sealing, AAD binding to `(provider, kind, key version)`, and key rotation. OAuth uses authorization-code + PKCE with persisted, refreshable tokens; Gemini, Antigravity, and generic profiles are supported.
- **Admin dashboard** — provider CRUD, route/default editing, credential controls, OAuth connect/disconnect, live diagnostics, flash toasts, and copy actions. Sessions are CSRF-protected and credentials are never rendered. The UI is feature-based under `internal/web/features/*` and uses embedded Tailwind/HTMX assets (no CDN, no CSS build step).
- **MITM interception** — optional local HTTPS interception for Antigravity, GitHub Copilot, and Kiro: root CA management, hosts/DNS toggles, and per-tool IDE model → gateway route aliases.
- **Realtime** — native OpenAI Realtime WebSocket passthrough, plus translated OpenAI Realtime → Gemini Live sessions for portable text, function tools, and raw PCM16 audio.
- **Persistence and state** — pure-Go SQLite (`modernc.org/sqlite`, zero CGO) for catalog, tokens, response state, and MITM aliases/DNS; stored Responses support `previous_response_id`, conversations, background jobs, and cancellation.
- **Observability** — structured JSON access logs, request correlation IDs, liveness/readiness/version endpoints, and graceful shutdown with streaming drain.
- **Strict architecture** — flat clean architecture with `internal/archtest` enforcing layer imports, handler boundaries, and admin UI feature boundaries.

## Quick start

### Run locally

Requirements: Go 1.27+.

```bash
go run ./cmd/kokekokkor
```

Open [http://localhost:8080/admin](http://localhost:8080/admin) and set everything up from the web UI — no environment variables or exports are required.

- **First visit**: create an admin password in the setup screen. It is hashed, stored locally, and remembered for future sign-ins; you stay signed in through an HttpOnly session cookie.
- **Add providers**: open **Providers**, add an OpenAI-compatible, Anthropic, or Gemini provider (ID, protocol, base URL), save it, then enter its API key.
- **Routing**: open **Routes & Defaults** to choose the fallback provider per protocol and add model routes with ordered failover targets.
- **Persistence**: catalog, routes, sealed credentials, tokens, response state, and MITM settings are stored in `~/.kokekokkor/kokekokkor.db`. The local credential encryption key is generated automatically at `~/.kokekokkor/credential.key`.

Once a provider and model route are configured in the dashboard, send a request through the OpenAI-compatible facade:

```bash
curl http://localhost:8080/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{
    "model": "my-route",
    "messages": [{"role": "user", "content": "Hello from kokekokkor"}]
  }'
```

- OpenAI-compatible clients: `http://localhost:8080/v1`
- Anthropic clients: `http://localhost:8080/v1/messages`
- Gemini clients: `http://localhost:8080/v1beta`
- Admin UI: `http://localhost:8080/admin`
- Health: `/health/live`, `/health/ready`, `/health/version`

If you choose to set `KOKEKOKKOR_API_KEY`, include `Authorization: Bearer <key>` on requests. Environment configuration remains available for automation and deployments — see [Configuration](#configuration).

### Docker

```bash
docker build -t kokekokkor .
docker run --rm -p 8080:8080 -v kokekokkor-data:/data kokekokkor
```

Open [http://localhost:8080/admin](http://localhost:8080/admin) and configure providers, API keys, routes, and the admin password in the web UI. The named volume keeps `~/.kokekokkor` state (SQLite database, generated credential key, and admin password hash) at `/data` across container restarts.

### Multi-provider routing

Providers and model aliases are managed from the dashboard:

1. Open **Providers** and add each upstream provider (`id`, protocol, base URL). Save the provider, then paste its API key.
2. Open **Routes & Defaults** and pick a default provider for OpenAI, Anthropic, or Gemini.
3. Add a model route such as `portable` with ordered targets in the form `provider[:model], ...`.
4. Send client requests using the route alias as `model`.

Each route is an ordered attempt plan. Same-protocol attempts stay transparent; cross-protocol attempts are decoded, compatibility-checked, translated, and re-encoded. Pre-commit failures may fall through to the next target; once downstream bytes are committed, the selected attempt is final.

## API reference

[docs/openapi.yaml](docs/openapi.yaml) is an OpenAPI 3.1 description of the whole listener:

- **Gateway surface** — `/health/*`, `/oauth/*`, `POST /admin/*` are specified in full, including session cookie, CSRF token, form fields, and mutation status codes.
- **Protocol facades** — `/v1/*` and `/v1beta/*` are transparent pass-throughs; the spec records routing, authentication, and pre-flight rejection behavior the gateway adds rather than vendor payloads.

Because the facades are transparent, error envelopes intentionally differ per protocol: OpenAI SDKs receive the OpenAI shape, Anthropic SDKs the Anthropic shape. The listener is server-to-server and emits no `Access-Control-Allow-*` headers or `OPTIONS` preflight responses; terminate CORS in a reverse proxy for an explicit allow-listed origin if needed.

```bash
make api-lint   # validate docs/openapi.yaml with Redocly
make api-docs   # render docs/api.html
```

`docs/openapi.yaml` also carries an `x-known-gaps` extension listing contract defects and deliberate non-changes.

## Configuration

All configuration is read from environment variables. See [.env.example](.env.example) for a ready-to-copy template.

### Core

| Variable | Default | Description |
| --- | --- | --- |
| `KOKEKOKKOR_ADDR` | `:8080` | HTTP listen address |
| `KOKEKOKKOR_SHUTDOWN_TIMEOUT` | `15s` | Graceful shutdown drain timeout |
| `KOKEKOKKOR_API_KEY` | empty | Optional client-facing gateway bearer key |
| `KOKEKOKKOR_DATA_DIR` | `~/.kokekokkor` | Local directory for SQLite state, generated credential key, and admin password hash |
| `KOKEKOKKOR_DATABASE_DSN` | `$KOKEKOKKOR_DATA_DIR/kokekokkor.db` | SQLite DSN; override to use a custom database path |
| `KOKEKOKKOR_PROVIDERS_JSON` | empty | Multi-provider catalog JSON |
| `KOKEKOKKOR_DEFAULT_PROVIDER_ID` | empty | Default OpenAI-compatible provider ID |
| `KOKEKOKKOR_MODEL_ROUTES_JSON` | `{}` | Model aliases and ordered attempt plans |
| `KOKEKOKKOR_OPENAI_BASE_URL` | empty | Single-provider OpenAI-compatible upstream shortcut |
| `KOKEKOKKOR_OPENAI_API_KEY` | empty | Single-provider OpenAI-compatible API key |
| `KOKEKOKKOR_OPENAI_PROVIDER_ID` | `default` | Provider ID used with the OpenAI shortcut |
| `KOKEKOKKOR_ANTHROPIC_BASE_URL` | empty | Anthropic upstream URL |
| `KOKEKOKKOR_ANTHROPIC_API_KEY` | empty | Anthropic API key |
| `KOKEKOKKOR_ANTHROPIC_PROVIDER_ID` | `anthropic` | Anthropic provider ID |
| `KOKEKOKKOR_ANTHROPIC_VERSION` | `2023-06-01` | Added when the client omits `anthropic-version` |
| `KOKEKOKKOR_GEMINI_BASE_URL` | empty | Gemini upstream URL |
| `KOKEKOKKOR_GEMINI_API_KEY` | empty | Gemini API key |
| `KOKEKOKKOR_GEMINI_PROVIDER_ID` | `gemini` | Gemini provider ID |

Provider IDs must be unique across protocols. `/health/live` reflects process liveness; `/health/ready` succeeds when the runtime has at least one usable protocol default or exact model route.

### Admin and credentials

| Variable | Default | Description |
| --- | --- | --- |
| `KOKEKOKKOR_ADMIN_ENABLED` | `true` | Enable or disable the admin dashboard |
| `KOKEKOKKOR_ADMIN_PASSWORD` | first-run setup in admin UI | Optional static admin password override; when unset, the first visit creates and remembers the password in `$KOKEKOKKOR_DATA_DIR/admin-password` |
| `KOKEKOKKOR_CREDENTIAL_KEYS_JSON` | auto-generated local key file | Optional versioned base64 32-byte encryption keys for rotation (requires active key version) |
| `KOKEKOKKOR_CREDENTIAL_ACTIVE_KEY_VERSION` | `local` with generated key | Active key version for credential sealing |

By default everything is configured through the web UI. The SQLite database is created automatically and seeded once from the environment catalog when present; later boots treat the persisted catalog as authoritative. When `KOKEKOKKOR_CREDENTIAL_KEYS_JSON` is not set, kokekokkor generates and stores a local AES-256 key in `$KOKEKOKKOR_DATA_DIR/credential.key` (0600) so credentials entered in the dashboard are sealed automatically. Existing credentials remain readable while rotating to a new active version with the environment variables.

The admin surface is enabled by default; navigating to `/` redirects to `/admin`. Sessions are CSRF-protected and stored secrets are never rendered. On a fresh data directory the first login page asks you to create an admin password; enter it once and it is remembered for later sign-ins. Set `KOKEKOKKOR_ADMIN_PASSWORD` only when you want to override the stored password from the environment.

## OAuth

OAuth uses authorization-code + PKCE with persisted token sets. Configure the public callback base URL and at least one profile or client ID:

```text
KOKEKOKKOR_OAUTH_PUBLIC_BASE_URL
KOKEKOKKOR_OAUTH_GEMINI_CLIENT_ID
KOKEKOKKOR_OAUTH_ANTIGRAVITY_CLIENT_ID
KOKEKOKKOR_OAUTH_ANTIGRAVITY_CLIENT_SECRET
KOKEKOKKOR_OAUTH_PROFILES_JSON
```

`KOKEKOKKOR_OAUTH_PUBLIC_BASE_URL` must be an absolute URL and must use HTTPS except for loopback hosts. `KOKEKOKKOR_OAUTH_PROFILES_JSON` supports `kind: "generic"`, `"gemini"`, or `"antigravity"` profiles with explicit authorization/token endpoints, scopes, and authorization parameters. Refreshed access tokens are persisted and used for native and translated provider calls; configured API keys remain the fallback when no OAuth token is available.

## MITM interception

kokekokkor can optionally intercept local IDE HTTPS traffic for **Antigravity**, **GitHub Copilot**, and **Kiro**, mapping IDE model names to gateway routes through a local Root CA and hosts overrides.

```text
KOKEKOKKOR_MITM_ENABLED=true
KOKEKOKKOR_MITM_ADDR=127.0.0.1:443
KOKEKOKKOR_MITM_DATA_DIR=~/.kokekokkor
KOKEKOKKOR_MITM_UPSTREAM_DNS=8.8.8.8:53
KOKEKOKKOR_MITM_DEBUG_DUMP=false
```

CLI helpers:

```bash
kokekokkor mitm status
kokekokkor mitm cert install
kokekokkor mitm cert uninstall
kokekokkor mitm dns enable <antigravity|copilot|kiro>
kokekokkor mitm dns disable <antigravity|copilot|kiro>
kokekokkor mitm dns disable-all
```

Binding port 443, trusting the Root CA, and editing hosts files may require elevated privileges or `setcap`. Intercepting IDE traffic may violate provider terms of service; use at your own risk. MITM status, root CA download, DNS toggles, and alias management are also available from the `/admin/mitm` page when the subsystem is configured.

## Development

```bash
make dev       # Air live reload + templ generation
make run       # go run ./cmd/kokekokkor
make build     # build ./bin/kokekokkor
make test      # unit + archtest + Playwright E2E
make race      # go test -race ./...
make fuzz      # short decoder fuzz smoke pass
make vet       # go vet ./...
make lint      # pinned staticcheck
make modcheck  # go mod tidy -diff + go mod verify
make templ     # regenerate internal/web/**/*_templ.go
make api-lint  # validate docs/openapi.yaml
make api-docs  # render docs/api.html
```

`make dev` runs Air (`air -c .air.toml`) and generates templ code before rebuilding into `./tmp/kokekokkor`. Generated `*_templ.go` files are committed; run `make templ` after editing any `.templ` file. Playwright browser tests live in `test/e2e` and use the bundled Chromium driver.

## Contributing

Issues and pull requests are welcome. Before opening a PR:

- Keep architecture and compatibility invariants intact — unsupported cross-protocol features must return `llm.CompatibilityError`, never approximate silently.
- Run `make test`, `make race`, `make vet`, and `make lint` (plus `make templ` if you edited templates).
- Preserve the admin UI feature boundaries enforced by `TestWebFeatureBoundaries`; do not add feature-to-feature imports or reintroduce `html/template` files under `internal/handler`.
- Read [AGENTS.md](AGENTS.md) for the repository guardrails and verification workflow.

## Security

Please report suspected vulnerabilities privately rather than opening a public issue with exploit details. Never commit real provider keys, OAuth secrets, or signing keys; use `.env` (gitignored) or your deployment secret store. Credentials stored in SQLite are sealed with AES-GCM-256, and admin sessions use HttpOnly/SameSite cookies with CSRF validation and restrictive security headers.

## License

MIT © 2026 [phongsathornpt](https://github.com/phongsathornpt). See [LICENSE](LICENSE).

## Acknowledgements

- [Catppuccin](https://github.com/catppuccin/catppuccin) Mocha palette for the admin UI theme
- [templ](https://templ.guide/) for typed Go templates
- [htmx](https://htmx.org/) and [Tailwind CSS](https://tailwindcss.com/) for embedded admin interactions and utilities
- Go standard library `net/http`, `modernc.org/sqlite`, and the Go community
