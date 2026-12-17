<p align="center">
  <img src="docs/assets/readme/banner.svg" alt="kokekokkor — One gateway. Every model route." width="100%" />
</p>

<p align="center">
  <a href="https://github.com/phongsathornpt/kokekokkor/actions/workflows/ci.yml"><img src="https://github.com/phongsathornpt/kokekokkor/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI" /></a>
  <img src="https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white" alt="Go 1.27" />
  <img src="https://img.shields.io/badge/OpenAPI-3.1-6BA539?logo=openapiinitiative&logoColor=white" alt="OpenAPI 3.1" />
  <img src="https://img.shields.io/badge/Admin%20UI-templ%20%2B%20HTMX%20%2B%20Tailwind-89b4fa" alt="Admin UI: templ + HTMX + Tailwind" />
  <img src="https://img.shields.io/badge/License-MIT-89b4fa" alt="MIT License" />
</p>

**kokekokkor** is a transparent LLM gateway and reverse proxy written in Go. Native protocol traffic stays on a zero-overhead fast path; cross-provider traffic enters an explicit canonical intermediate representation only when protocols differ.

It speaks OpenAI, Anthropic, and Gemini on the client side, routes across multiple upstream providers with ordered fallback, manages encrypted credentials and OAuth tokens, and ships a local admin UI plus a MITM proxy for IDE tooling.

> Cross-protocol support is deliberately strict: unsupported semantics return an explicit compatibility error instead of being silently approximated. See [COMPATIBILITY.md](COMPATIBILITY.md) for the current matrix.

## Features

- **Transparent native fast path** — same-protocol requests stream through without decoding or buffering.
- **Cross-protocol translation** — OpenAI Chat Completions / Responses, Anthropic Messages, and Gemini `generateContent` are translated buffered and streaming through the canonical IR.
- **Ordered routing and fallback** — lock-free route plans with failover chains; retryable upstream statuses (`429`, `500`, `502`, `503`, `504`, `529`) and pre-commit compatibility errors may fall through, but fallback stops once response bytes or headers are committed.
- **Credentials and OAuth** — SQLite-persisted catalogs and AES-GCM-256 sealed credentials with AAD binding and versioned key rotation; OAuth uses authorization-code + PKCE for Gemini, Antigravity, and generic profiles.
- **Admin dashboard** — manage providers, routes/defaults, credentials, OAuth, MITM, and diagnostics through embedded `templ` + HTMX + Tailwind assets, with CSRF-protected sessions and Catppuccin themes/densities.
- **MITM interception** — optional local HTTPS interception for Antigravity, GitHub Copilot, and Kiro: root CA management, hosts/DNS toggles, and IDE model → gateway route aliases.
- **Realtime, persistence, and operations** — OpenAI Realtime passthrough and translated Gemini Live sessions; pure-Go SQLite (`modernc.org/sqlite`, zero CGO) including stored Responses; structured JSON logs, health endpoints, and graceful shutdown.

## Quick start

Requirements: Go 1.27+.

```bash
go run ./cmd/kokekokkor
```

Open [http://localhost:8080/admin](http://localhost:8080/admin) — the admin dashboard is enabled by default and can be configured entirely from the web UI:

- **First visit**: create an admin password. It is hashed and stored locally, and sessions use an HttpOnly cookie.
- **Providers**: add an OpenAI-compatible, Anthropic, or Gemini provider (ID, protocol, base URL), then enter its API key.
- **Routes**: choose a default provider per protocol and define model routes with ordered failover targets such as `provider[:model], ...`.
- **Persistence**: state lives in `~/.kokekokkor/kokekokkor.db`; the credential encryption key is generated at `~/.kokekokkor/credential.key`.

Send a request through the OpenAI-compatible facade once a route is configured:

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

If `KOKEKOKKOR_API_KEY` is set, include `Authorization: Bearer <key>` on requests. See [Configuration](#configuration) for environment-variable deployments.

### Docker

```bash
docker build -t kokekokkor .
docker run --rm -p 8080:8080 -v kokekokkor-data:/data kokekokkor
```

The named volume keeps `~/.kokekokkor` state (SQLite database, credential key, admin password hash) at `/data` across restarts.

## API reference

[docs/openapi.yaml](docs/openapi.yaml) describes the whole listener: gateway endpoints (`/health/*`, `/oauth/*`, `POST /admin/*`) including auth, CSRF, forms, and status codes; protocol facades (`/v1/*`, `/v1beta/*`) document the routing and rejection behavior added by the gateway rather than vendor payloads.

Error envelopes intentionally match the protocol, and the listener emits no `Access-Control-Allow-*` headers or `OPTIONS` preflight responses; terminate CORS in a reverse proxy for explicit origins.

## Configuration

All configuration is read from environment variables; see [.env.example](.env.example) for a template.

### Core

| Variable | Default | Description |
| --- | --- | --- |
| `KOKEKOKKOR_ADDR` | `:8080` | HTTP listen address |
| `KOKEKOKKOR_SHUTDOWN_TIMEOUT` | `15s` | Graceful shutdown drain timeout |
| `KOKEKOKKOR_API_KEY` | empty | Optional client-facing gateway bearer key |
| `KOKEKOKKOR_DATA_DIR` | `~/.kokekokkor` | Directory for SQLite state, credential key, and admin password hash |
| `KOKEKOKKOR_DATABASE_DSN` | `$KOKEKOKKOR_DATA_DIR/kokekokkor.db` | SQLite DSN override |
| `KOKEKOKKOR_PROVIDERS_JSON` | empty | Multi-provider catalog JSON |
| `KOKEKOKKOR_DEFAULT_PROVIDER_ID` | empty | Default OpenAI-compatible provider ID |
| `KOKEKOKKOR_MODEL_ROUTES_JSON` | `{}` | Model aliases and ordered attempt plans |
| `KOKEKOKKOR_OPENAI_BASE_URL` | empty | Single-provider OpenAI-compatible upstream URL |
| `KOKEKOKKOR_OPENAI_API_KEY` | empty | Single-provider OpenAI-compatible API key |
| `KOKEKOKKOR_OPENAI_PROVIDER_ID` | `default` | Provider ID for the OpenAI shortcut |
| `KOKEKOKKOR_ANTHROPIC_BASE_URL` | empty | Anthropic upstream URL |
| `KOKEKOKKOR_ANTHROPIC_API_KEY` | empty | Anthropic API key |
| `KOKEKOKKOR_ANTHROPIC_PROVIDER_ID` | `anthropic` | Anthropic provider ID |
| `KOKEKOKKOR_ANTHROPIC_VERSION` | `2023-06-01` | Added when the client omits `anthropic-version` |
| `KOKEKOKKOR_GEMINI_BASE_URL` | empty | Gemini upstream URL |
| `KOKEKOKKOR_GEMINI_API_KEY` | empty | Gemini API key |
| `KOKEKOKKOR_GEMINI_PROVIDER_ID` | `gemini` | Gemini provider ID |

Provider IDs must be unique across protocols. `/health/live` reflects process liveness; `/health/ready` succeeds when at least one usable protocol default or exact model route exists.

### Admin and credentials

| Variable | Default | Description |
| --- | --- | --- |
| `KOKEKOKKOR_ADMIN_ENABLED` | `true` | Enable or disable the admin dashboard |
| `KOKEKOKKOR_ADMIN_PASSWORD` | first-run setup in admin UI | Static admin password override; otherwise stored at `$KOKEKOKKOR_DATA_DIR/admin-password` |
| `KOKEKOKKOR_CREDENTIAL_KEYS_JSON` | auto-generated local key file | Versioned base64 32-byte keys for rotation (requires active key version) |
| `KOKEKOKKOR_CREDENTIAL_ACTIVE_KEY_VERSION` | `local` with generated key | Active key version for credential sealing |

The database is created automatically and seeded once from the environment catalog when present; afterward the persisted catalog is authoritative. Without `KOKEKOKKOR_CREDENTIAL_KEYS_JSON`, a 0600 AES-256 key is generated at `$KOKEKOKKOR_DATA_DIR/credential.key` so dashboard-entered credentials are sealed automatically; existing credentials remain readable while rotating with environment keys.

## OAuth

OAuth uses authorization-code + PKCE with persisted, refreshable token sets:

```text
KOKEKOKKOR_OAUTH_PUBLIC_BASE_URL
KOKEKOKKOR_OAUTH_GEMINI_CLIENT_ID
KOKEKOKKOR_OAUTH_ANTIGRAVITY_CLIENT_ID
KOKEKOKKOR_OAUTH_ANTIGRAVITY_CLIENT_SECRET
KOKEKOKKOR_OAUTH_PROFILES_JSON
```

`KOKEKOKKOR_OAUTH_PUBLIC_BASE_URL` must be an absolute URL and use HTTPS except for loopback hosts. `KOKEKOKKOR_OAUTH_PROFILES_JSON` supports `kind: "generic"`, `"gemini"`, or `"antigravity"` profiles. Configured API keys remain the fallback when no OAuth token is available.

## MITM interception

Optionally intercept local IDE HTTPS traffic for **Antigravity**, **GitHub Copilot**, and **Kiro**, mapping IDE model names to gateway routes:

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

Binding port 443, trusting the Root CA, and editing hosts may require elevated privileges or `setcap`. Intercepting IDE traffic may violate provider terms of service; use at your own risk. Status, root CA download, DNS toggles, and alias management are also available at `/admin/mitm`.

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

Generated `*_templ.go` files are committed; run `make templ` after editing any `.templ` file. Playwright tests live in `test/e2e`.

## Contributing

Issues and pull requests are welcome. Keep architecture and compatibility invariants intact, run `make test`, `make race`, `make vet`, and `make lint` before opening a PR, and read [AGENTS.md](AGENTS.md) for repository guardrails.

## Security

Report suspected vulnerabilities privately rather than opening a public issue with exploit details. Never commit real provider keys, OAuth secrets, or signing keys; use `.env` (gitignored) or a deployment secret store. Stored credentials are sealed with AES-GCM-256, and admin sessions use HttpOnly/SameSite cookies with CSRF validation and restrictive security headers.

## License

MIT © 2026 [phongsathornpt](https://github.com/phongsathornpt). See [LICENSE](LICENSE).

## Acknowledgements

- [Catppuccin](https://github.com/catppuccin/catppuccin) palettes (Mocha, Macchiato, Frappé, Latte) for the admin UI themes
- [templ](https://templ.guide/) for typed Go templates
- [htmx](https://htmx.org/) and [Tailwind CSS](https://tailwindcss.com/) for embedded admin interactions and utilities
- Go standard library `net/http`, `modernc.org/sqlite`, and the Go community
