<p align="center">
  <img src="docs/assets/readme/banner.svg" alt="kokekokkor — One gateway. Every model route." width="100%" />
</p>

<p align="center">
  <a href="https://github.com/phongsathornpt/kokekokkor/actions/workflows/ci.yml"><img src="https://github.com/phongsathornpt/kokekokkor/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI" /></a>
  <a href="https://github.com/phongsathornpt/kokekokkor/releases/latest"><img src="https://img.shields.io/github/v/release/phongsathornpt/kokekokkor?sort=semver" alt="Latest release" /></a>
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

## Install

Install the latest release into `~/.local/bin` and link both `kokekokkor` and
`kkkk` to the same binary:

```bash
curl -fsSL https://raw.githubusercontent.com/phongsathornpt/kokekokkor/main/scripts/install.sh | sh
```

Pin a version or install to another directory:

```bash
curl -fsSL https://raw.githubusercontent.com/phongsathornpt/kokekokkor/main/scripts/install.sh | sh -s -- --version v0.0.1 --dir /usr/local/bin
```

The script detects Linux/macOS and `amd64`/`arm64`, verifies `checksums.txt`,
installs `kokekokkor`, and creates `kkkk` as a symlink to it. Both names accept
the same commands:

```bash
kkkk --headless --host 127.0.0.1 --port 8080
kokekokkor status --url http://127.0.0.1:8080
kkkk version
```

If `~/.local/bin` is not on your `PATH`, the script prints the `export PATH`
line to add to your shell profile. Windows users can download the `.zip` from
the [latest release](https://github.com/phongsathornpt/kokekokkor/releases/latest).

## Quick start

Requirements: Go 1.27+ (or use the install script above).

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

If `KOKEKOKKOR_API_KEY` is set, include `Authorization: Bearer <key>` on requests. See [Configuration](#configuration) for the runtime environment variables.

### Run modes

**CLI mode** — one binary exposes server lifecycle commands, probing, build
info, and the MITM helpers:

```bash
kokekokkor                                                  # interactive TTY: gateway + TUI (non-TTY: server JSON logs)
kokekokkor serve --host 127.0.0.1 --port 8080               # server-only mode with explicit listen flags
kokekokkor tui                                              # start gateway + Bubble Tea TUI
kokekokkor tui --attach http://127.0.0.1:8080               # attach TUI to a running local gateway
kokekokkor tray                                             # run gateway in the system tray / menu bar
kokekokkor --tray                                           # same as `kokekokkor tray`
kokekokkor status                                           # probe /health/version + /health/ready
kokekokkor status --url http://127.0.0.1:8080 --json
kokekokkor version
kokekokkor --version                                        # same output, root flag
```

**Interactive TUI & System Tray** — built with pure Go (`CGO_ENABLED=0`):
- **TUI tabs (`1`–`5`)**: Overview, Live Logs, Providers (toggle / set masked API key), Routes (add / edit / delete), and MITM (start/stop, trust Root CA, toggle per-tool DNS).
- **Quick actions**: `w` opens the Admin Web UI, `h` hides to tray (keeps the server running in-process on macOS; spawns a detached `kokekokkor tray` on Windows/Linux), and `q` quits.
- **Attach auth**: `kokekokkor tui --attach` authenticates with `<dataDir>/auth/cli-secret` (`0600`) via an HMAC-derived `X-Kokekokkor-CLI-Token` header restricted strictly to loopback callers (`127.0.0.1` / `::1`).
- **Tray icons**: canonical SVGs live in `internal/platform/tray/assets/`; regenerate embedded PNG/ICO files with `make tray-icons`.

`kokekokkor status` exits `0` only when `/health/ready` reports `ready`:

```text
$ kokekokkor status --url http://127.0.0.1:8080
url:        http://127.0.0.1:8080
version:    v1.0.0
go:         go1.27.0
commit:     3f9a2b1c4d5e
ready:      true
```

**Headless mode** — an API-only service with no admin dashboard, for CI jobs,
containers, and remote servers. The flag works at the root (9router-style) or
after `serve`, and `KOKEKOKKOR_HEADLESS=true` does the same thing:

```bash
kokekokkor --headless --host 127.0.0.1 --port 8080
kokekokkor serve --headless
KOKEKOKKOR_HEADLESS=true kokekokkor serve
```

In headless mode `/admin` is not mounted and answers `404`; only `/v1/*`,
`/v1beta/*`, `/health/*`, and OAuth callback routes are served. Providers,
routes, and credentials are read from the SQLite catalog in
`KOKEKOKKOR_DATA_DIR`, so provision them once with the dashboard and mount the
same data directory in headless deployments. Headless takes precedence over
`KOKEKOKKOR_ADMIN_ENABLED`.

### Docker

Published on every `v*` release as multi-arch images (`linux/amd64`,
`linux/arm64`):

```bash
docker pull ghcr.io/phongsathornpt/kokekokkor:latest
```

Run the normal dashboard-enabled gateway:

```bash
docker run -d --name kokekokkor \
  -p 8080:8080 \
  -v kokekokkor-data:/data \
  ghcr.io/phongsathornpt/kokekokkor:latest
```

Run headless (API-only, no admin dashboard):

```bash
docker run -d --name kokekokkor \
  -p 8080:8080 \
  -v kokekokkor-data:/data \
  ghcr.io/phongsathornpt/kokekokkor:latest --headless
```

Headless with a client-facing gateway key and env-driven headless flag:

```bash
docker run -d --name kokekokkor \
  -p 8080:8080 \
  -e KOKEKOKKOR_API_KEY="$GATEWAY_KEY" \
  -e KOKEKOKKOR_HEADLESS=true \
  -v kokekokkor-data:/data \
  ghcr.io/phongsathornpt/kokekokkor:latest
```

Verify a running container:

```bash
docker run --rm ghcr.io/phongsathornpt/kokekokkor:latest version
docker exec kokekokkor /usr/local/bin/kokekokkor status --url http://127.0.0.1:8080
```

Build locally without waiting for a release:

```bash
docker build --build-arg VERSION=v0.0.0-local -t kokekokkor .
docker run --rm -p 8080:8080 -v kokekokkor-data:/data kokekokkor
```

The named volume keeps state (SQLite database, credential key, admin password
hash) at `/data` across restarts, so a container provisioned through the
dashboard can be restarted or swapped for a headless container with the same
catalog. Images run as `nonroot` (UID 65532) on distroless.

## API reference

[docs/openapi.yaml](docs/openapi.yaml) describes the whole listener: gateway endpoints (`/health/*`, `/oauth/*`, `POST /admin/*`) including auth, CSRF, forms, and status codes; protocol facades (`/v1/*`, `/v1beta/*`) document the routing and rejection behavior added by the gateway rather than vendor payloads.

Error envelopes intentionally match the protocol, and the listener emits no `Access-Control-Allow-*` headers or `OPTIONS` preflight responses; terminate CORS in a reverse proxy for explicit origins.

## Configuration

Runtime settings are read from process environment variables. Providers, API keys, protocol defaults, and model routes are configured **only in the admin UI** and stored in SQLite — there are no environment-variable catalog shortcuts.

### Runtime

| Variable | Default | Description |
| --- | --- | --- |
| `KOKEKOKKOR_ADDR` | `:8080` | HTTP listen address (`--addr` on `serve` overrides it) |
| `KOKEKOKKOR_HEADLESS` | `false` | API-only mode; disables the admin dashboard (same as `--headless`) |
| `KOKEKOKKOR_SHUTDOWN_TIMEOUT` | `15s` | Graceful shutdown drain timeout |
| `KOKEKOKKOR_API_KEY` | empty | Optional client-facing gateway bearer key |
| `KOKEKOKKOR_DATA_DIR` | `~/.kokekokkor` | Directory for SQLite state, credential key, and admin password hash |
| `KOKEKOKKOR_DATABASE_DSN` | `$KOKEKOKKOR_DATA_DIR/kokekokkor.db` | SQLite DSN override |

Provider IDs must be unique across protocols. `/health/live` reflects process liveness; `/health/ready` succeeds when at least one usable protocol default or exact model route exists.

### Admin and credentials

| Variable | Default | Description |
| --- | --- | --- |
| `KOKEKOKKOR_ADMIN_ENABLED` | `true` | Enable or disable the admin dashboard |
| `KOKEKOKKOR_ADMIN_PASSWORD` | first-run setup in admin UI | Static admin password override; otherwise stored at `$KOKEKOKKOR_DATA_DIR/admin-password` |
| `KOKEKOKKOR_CREDENTIAL_KEYS_JSON` | auto-generated local key file | Versioned base64 32-byte keys for rotation (requires active key version) |
| `KOKEKOKKOR_CREDENTIAL_ACTIVE_KEY_VERSION` | `local` with generated key | Active key version for credential sealing |

The SQLite catalog is created automatically and edited only through the admin dashboard. Without `KOKEKOKKOR_CREDENTIAL_KEYS_JSON`, a 0600 AES-256 key is generated at `$KOKEKOKKOR_DATA_DIR/credential.key` so dashboard-entered credentials are sealed automatically; existing credentials remain readable while rotating with environment keys.

## OAuth

OAuth uses authorization-code + PKCE with persisted, refreshable token sets:

```text
KOKEKOKKOR_OAUTH_PUBLIC_BASE_URL
KOKEKOKKOR_OAUTH_GEMINI_CLIENT_ID
KOKEKOKKOR_OAUTH_ANTIGRAVITY_CLIENT_ID
KOKEKOKKOR_OAUTH_ANTIGRAVITY_CLIENT_SECRET
KOKEKOKKOR_OAUTH_PROFILES_JSON
```

`KOKEKOKKOR_OAUTH_PUBLIC_BASE_URL` must be an absolute URL and use HTTPS except for loopback hosts. `KOKEKOKKOR_OAUTH_PROFILES_JSON` supports `kind: "generic"`, `"gemini"`, or `"antigravity"` profiles; each profile's `provider_id` matches a provider created in the admin UI. Configured API keys remain the fallback when no OAuth token is available.

### OpenCode Go device login

When SQLite persistence and encrypted credential storage are available (the default generated key is enough), the built-in `opencode-go` profile uses OpenCode Console's OAuth device-code flow. No OAuth environment variables or public callback URL are required. In the admin UI, create an OpenAI-protocol provider whose provider ID is `opencode-go` with base URL `https://opencode.ai/inference/go/openai/v1`, then use **Connect OAuth** for that provider to receive a user code and approve it in OpenCode Console. The device code never reaches the browser; tokens are sealed in SQLite and refresh automatically, rotating both tokens. Disconnecting OAuth cancels any pending login.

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
make release-snapshot  # local GoReleaser dry run into dist/
```

Generated `*_templ.go` files are gitignored; run `make templ` (or any `make` build/test target, which generates them first) after editing any `.templ` file. Playwright tests live in `test/e2e`.

## Releases

Releases are cut from SemVer tags. Pushing a tag runs the reusable CI suite first, then publishes GitHub Release archives and multi-arch container images from the same commit:

```bash
git tag -a v1.0.0 -m "v1.0.0"
git push origin v1.0.0
```

- **Binaries:** `linux`, `macOS`, and `windows` archives for `amd64` and `arm64`, plus `checksums.txt`, built by GoReleaser (`.goreleaser.yaml`).
- **Container images:** `ghcr.io/phongsathornpt/kokekokkor` with `X.Y.Z`, `X.Y`, `X`, `sha-<short>`, and `latest` tags (pre-releases do not move `latest`).
- **Pipeline and runbook:** [docs/RELEASE.md](docs/RELEASE.md) covers the planned stages, version injection, local dry runs, verification, and rollback.

## Contributing

Issues and pull requests are welcome. Keep architecture and compatibility invariants intact, run `make test`, `make race`, `make vet`, and `make lint` before opening a PR, and read [AGENTS.md](AGENTS.md) for repository guardrails.

## Security

Report suspected vulnerabilities privately rather than opening a public issue with exploit details. Never commit real provider keys, OAuth secrets, or signing keys; supply runtime secrets from a deployment secret store. Stored credentials are sealed with AES-GCM-256, and admin sessions use HttpOnly/SameSite cookies with CSRF validation and restrictive security headers.

## License

MIT © 2026 [phongsathornpt](https://github.com/phongsathornpt). See [LICENSE](LICENSE).

## Acknowledgements

- [Catppuccin](https://github.com/catppuccin/catppuccin) palettes (Mocha, Macchiato, Frappé, Latte) for the admin UI themes
- [templ](https://templ.guide/) for typed Go templates
- [htmx](https://htmx.org/) and [Tailwind CSS](https://tailwindcss.com/) for embedded admin interactions and utilities
- Go standard library `net/http`, `modernc.org/sqlite`, and the Go community
