# syntax=docker/dockerfile:1

FROM golang:1.27 AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/kokekokkor ./cmd/kokekokkor

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /out/kokekokkor /usr/local/bin/kokekokkor

ENV KOKEKOKKOR_ADDR=:8080
EXPOSE 8080

USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/kokekokkor"]
