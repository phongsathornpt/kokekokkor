APP := kokekokkor
FUZZ_TIME ?= 10s
TEMPL ?= $(shell which templ 2>/dev/null || echo $(HOME)/go/bin/templ)

.PHONY: run dev test race fuzz modcheck vet lint build templ tray-icons api-lint api-docs perf-admin release-snapshot

templ:
	$(TEMPL) generate -path ./internal/web

tray-icons:
	./scripts/gen-tray-icons.sh

run: templ
	go run ./cmd/kokekokkor

dev: templ
	air -c .air.toml

test: templ
	go test ./...

race: templ
	go test -race ./...

# Wire decoders live in internal/handler; Go runs one fuzz target per package
# per invocation, so each target gets its own go test call.
FUZZ_PKG := ./internal/handler

fuzz: templ
	go test $(FUZZ_PKG) -run='^$$' -fuzz='^FuzzDecode$$' -fuzztime=$(FUZZ_TIME)
	go test $(FUZZ_PKG) -run='^$$' -fuzz='^FuzzDecodeChatRequest$$' -fuzztime=$(FUZZ_TIME)
	go test $(FUZZ_PKG) -run='^$$' -fuzz='^FuzzDecodeMessagesRequest$$' -fuzztime=$(FUZZ_TIME)
	go test $(FUZZ_PKG) -run='^$$' -fuzz='^FuzzDecodeGenerateContentRequest$$' -fuzztime=$(FUZZ_TIME)
	go test $(FUZZ_PKG) -run='^$$' -fuzz='^FuzzDecodeResponsesRequest$$' -fuzztime=$(FUZZ_TIME)

modcheck: templ
	go mod tidy -diff
	go mod verify

vet: templ
	go vet ./...

# staticcheck is pinned so a release cannot start failing CI on its own. The
# tool is installed outside the module graph; staticcheck.conf owns the check
# set. See the ST1005 note in that file for the one exemption.
STATICCHECK_VERSION := 2026.2.2

lint: templ
	go run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) ./...

# docs/openapi.yaml is the source of truth for the gateway's own surface plus
# the facade contracts. Lint runs through npx so there is no new Go or Node
# dependency in the module graph.
api-lint:
	npx --yes @redocly/cli@latest lint docs/openapi.yaml --config docs/redocly.yaml

api-docs:
	npx --yes @redocly/cli@latest build-docs docs/openapi.yaml -o docs/api.html

build: templ
	mkdir -p bin
	go build -trimpath -o bin/$(APP) ./cmd/kokekokkor

perf-admin: templ
	./scripts/perf-admin.sh

# Dry-run the release pipeline locally: builds every OS/arch archive into dist/
# without publishing. Mirrors .goreleaser.yaml used by .github/workflows/release.yml.
release-snapshot: templ
	@command -v goreleaser >/dev/null 2>&1 || { echo "goreleaser not installed: go install github.com/goreleaser/goreleaser/v2@latest"; exit 1; }
	goreleaser release --snapshot --clean
