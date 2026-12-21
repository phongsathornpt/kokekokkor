# Release plan and runbook

This document is the plan behind `.github/workflows/release.yml` and
`.goreleaser.yaml`: what a release produces, how versions are injected, which
secrets are required, and how to verify or roll back a bad release.

## Goals

1. **One tag, one release.** Pushing `vX.Y.Z` is the only manual action. It
   publishes GitHub Release artifacts and multi-arch container images on GHCR
   from the same commit.
2. **Never release unverified code.** The release pipeline calls the full CI
   workflow (`ci.yml`) as a reusable workflow before any artifact is published.
3. **Reproducible identity.** The binary and the image report the same version,
   commit, and build date through `kokekokkor version`, `--version`, and
   `GET /health/version`.
4. **Two runtime shapes.** The same binary supports CLI mode (`serve`,
   `status`, `version`, `mitm ...`) and API-only headless mode
   (`kokekokkor --headless`), and the image can run either.

## Pipeline

```text
tag push vX.Y.Z
      │
      ▼
┌──────────────────────────────────────────────────────────────┐
│ verify  (reusable .github/workflows/ci.yml)                   │
│ go mod tidy -diff · gofmt · vet · staticcheck · go test -race │
│ fuzz smoke · go build                                         │
└──────────────────────────┬───────────────────────────────────┘
                           │ needs: verify
          ┌────────────────┴─────────────────┐
          ▼                                  ▼
┌──────────────────────────┐      ┌──────────────────────────────┐
│ binaries                 │      │ docker                       │
│ goreleaser release       │      │ buildx linux/amd64+arm64     │
│ linux/macOS/windows      │      │ GHCR                         │
│ amd64/arm64              │      │ semver + latest tags         │
│ checksums.txt            │      │ SBOM + provenance            │
│ GitHub Release           │      │ no CGO                       │
└──────────────────────────┘      └──────────────────────────────┘
```

Both publish jobs run in parallel after verification. If either fails, rerun
that job from the Actions UI; it is safe to rerun because GoReleaser overwrites
the release assets for the tag and Docker tags are immutable-by-digest pushes
of the same commit.

## Versioning

- Tags follow [SemVer](https://semver.org/): `vMAJOR.MINOR.PATCH`.
- Pre-release tags (for example `v1.2.0-rc.1`) produce GitHub pre-releases and
  semver image tags, but do **not** move `latest` because the `latest` tag is
  only enabled when the tag name contains no `-`.
- Version values are injected at link time into `internal/version`:

  | Build | `Version` | `Commit` | `Date` |
  | --- | --- | --- | --- |
  | GoReleaser | tag (`v1.2.3`) | short SHA | build timestamp |
  | `docker build` | `VERSION` arg (default `devel`) | `COMMIT` arg | `BUILD_DATE` arg |
  | `go install ...@v1.2.3` | module version | VCS metadata | empty |
  | `go run` / `go build` | `devel` | VCS metadata | empty |

## Artifacts

| Artifact | Location |
| --- | --- |
| Binary archives (`tar.gz`, `zip` on Windows) | GitHub Release for the tag |
| `checksums.txt` | GitHub Release |
| Linux/macOS/Windows `amd64` + `arm64` | every archive |
| Container image | `ghcr.io/phongsathornpt/kokekokkor` |

Image tags per release: `X.Y.Z`, `X.Y`, `X`, `sha-<short>`, and `latest` for
stable tags.

## Required configuration

| Name | Type | Purpose |
| --- | --- | --- |
| `GITHUB_TOKEN` | automatic | Create the GitHub Release; push to GHCR |

GHCR uses the workflow `GITHUB_TOKEN`; no extra PAT or registry secret is
needed as long as the repository's *Workflow permissions* allow package writes
(the workflow requests `packages: write`).

The image runs as `nonroot` (UID 65532) on
`gcr.io/distroless/static-debian12:nonroot` with `/data` as the state volume.

## Runbook

1. **Prepare `main`.** Confirm the CI badge is green on the commit that will be
   tagged. Update `COMPATIBILITY.md` / `docs/openapi.yaml` if the surface
   changed.
2. **Tag and push.**
   ```bash
   git tag -a v1.0.0 -m "v1.0.0"
   git push origin v1.0.0
   ```
3. **Watch the run.** `verify` must pass before `binaries` and `docker` start.
4. **Verify the release.**
   ```bash
   gh release view v1.0.0
   docker run --rm ghcr.io/phongsathornpt/kokekokkor:v1.0.0 version
   curl -fsS http://127.0.0.1:8080/health/version
   ```
   The `version` output must match the tag.
5. **Smoke the headless shape.**
   ```bash
   docker run --rm -p 8080:8080 ghcr.io/phongsathornpt/kokekokkor:v1.0.0 --headless &
   kokekokkor status --url http://127.0.0.1:8080
   ```

## Local dry run

GoReleaser builds every archive without publishing:

```bash
go install github.com/goreleaser/goreleaser/v2@latest
make release-snapshot
ls dist/
```

Container build check (requires templ generation inside the Dockerfile):

```bash
docker build --build-arg VERSION=v0.0.0-local -t kokekokkor:local .
docker run --rm kokekokkor:local version
```

CLI and headless checks without Docker:

```bash
make build
./bin/kokekokkor version
./bin/kokekokkor serve --headless --host 127.0.0.1 --port 18080 &
./bin/kokekokkor status --host 127.0.0.1 --port 18080
kill %1
```

## Rollback

- **Bad binary:** delete the GitHub Release assets or mark the release as a
  pre-release; users installing `@latest` are not affected until the tag is
  republished. Prefer cutting `vX.Y.(Z+1)` with the fix.
- **Bad image:** images are content-addressed. Repoint `latest` to the previous
  digest, or instruct operators to pin `X.Y.Z` / digest. Do not delete immutable
  tags that downstream manifests may reference.
- **Catalog compatibility:** the release does not migrate SQLite automatically;
  operators restore the `/data` volume snapshot matching the previous version.

## Future extensions

- `edge` image on every `main` push (same Docker job, `type=raw,value=edge`).
- Homebrew tap and `winget` manifests generated by GoReleaser.
- SLSA provenance verification in the README install instructions.
