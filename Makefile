APP := kokekokkor
FUZZ_TIME ?= 10s

.PHONY: run dev test race fuzz modcheck vet build api-lint api-docs

run:
	go run ./cmd/kokekokkor

dev:
	air -c .air.toml

test:
	go test ./...

race:
	go test -race ./...

# Wire decoders live in internal/handler; Go runs one fuzz target per package
# per invocation, so each target gets its own go test call.
FUZZ_PKG := ./internal/handler

fuzz:
	go test $(FUZZ_PKG) -run='^$$' -fuzz='^FuzzDecode$$' -fuzztime=$(FUZZ_TIME)
	go test $(FUZZ_PKG) -run='^$$' -fuzz='^FuzzDecodeChatRequest$$' -fuzztime=$(FUZZ_TIME)
	go test $(FUZZ_PKG) -run='^$$' -fuzz='^FuzzDecodeMessagesRequest$$' -fuzztime=$(FUZZ_TIME)
	go test $(FUZZ_PKG) -run='^$$' -fuzz='^FuzzDecodeGenerateContentRequest$$' -fuzztime=$(FUZZ_TIME)
	go test $(FUZZ_PKG) -run='^$$' -fuzz='^FuzzDecodeResponsesRequest$$' -fuzztime=$(FUZZ_TIME)

modcheck:
	go mod tidy -diff
	go mod verify

vet:
	go vet ./...

# docs/openapi.yaml is the source of truth for the gateway's own surface plus
# the facade contracts. Lint runs through npx so there is no new Go or Node
# dependency in the module graph.
api-lint:
	npx --yes @redocly/cli@latest lint docs/openapi.yaml --config docs/redocly.yaml

api-docs:
	npx --yes @redocly/cli@latest build-docs docs/openapi.yaml -o docs/api.html

build:
	mkdir -p bin
	go build -trimpath -o bin/$(APP) ./cmd/kokekokkor
