# syntax=docker/dockerfile:1

FROM golang:1.27-alpine AS builder
WORKDIR /src

RUN apk add --no-cache ca-certificates tzdata

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/kosmikpod-server ./cmd/server

FROM alpine:3.21 AS runtime
WORKDIR /app

RUN apk add --no-cache ca-certificates tzdata wget \
 && addgroup -S kosmik && adduser -S -G kosmik kosmik

COPY --from=builder /out/kosmikpod-server /app/kosmikpod-server

USER kosmik
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8080/health || exit 1

ENTRYPOINT ["/app/kosmikpod-server"]
