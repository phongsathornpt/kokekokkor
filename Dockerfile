# syntax=docker/dockerfile:1

FROM golang:1.27 AS builder

ARG VERSION=devel
ARG COMMIT=unknown
ARG BUILD_DATE=unknown
ARG TEMPL_VERSION=v0.3.1070

WORKDIR /src

RUN go install github.com/a-h/templ/cmd/templ@${TEMPL_VERSION}

COPY go.mod go.sum ./
RUN go mod download

COPY . .

# Generated *_templ.go files are gitignored, so the container always generates
# the admin UI from the checked-in *.templ sources.
RUN templ generate -path ./internal/web

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags="-s -w \
      -X github.com/phongsathornpt/kokekokkor/internal/version.Version=${VERSION} \
      -X github.com/phongsathornpt/kokekokkor/internal/version.Commit=${COMMIT} \
      -X github.com/phongsathornpt/kokekokkor/internal/version.Date=${BUILD_DATE}" \
    -o /out/kokekokkor ./cmd/kokekokkor \
    && mkdir -p /out/data && chown 65532:65532 /out/data

FROM gcr.io/distroless/static-debian12:nonroot

LABEL org.opencontainers.image.title="kokekokkor" \
      org.opencontainers.image.description="Transparent LLM gateway and reverse proxy" \
      org.opencontainers.image.source="https://github.com/phongsathornpt/kokekokkor" \
      org.opencontainers.image.licenses="MIT"

COPY --from=builder /out/kokekokkor /usr/local/bin/kokekokkor
COPY --from=builder --chown=65532:65532 /out/data /data

ENV KOKEKOKKOR_ADDR=:8080
ENV KOKEKOKKOR_DATA_DIR=/data
VOLUME ["/data"]
EXPOSE 8080

USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/kokekokkor"]
