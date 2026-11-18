APP := kokekokkor

.PHONY: run test race modcheck vet build

run:
	go run ./cmd/kokekokkor

test:
	go test ./...

race:
	go test -race ./...

modcheck:
	go mod tidy -diff
	go mod verify

vet:
	go vet ./...

build:
	mkdir -p bin
	go build -trimpath -o bin/$(APP) ./cmd/kokekokkor
