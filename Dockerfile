# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS builder

WORKDIR /src

RUN apk add --no-cache ca-certificates tzdata

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/roadko-api ./cmd/api

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S roadko \
    && adduser -S -G roadko roadko

WORKDIR /app
COPY --from=builder /out/roadko-api /app/roadko-api

USER roadko
EXPOSE 8080

ENTRYPOINT ["/app/roadko-api"]
