# Dockerfile for noteclaw (NoteDiscovery Go rewrite)

# --- Stage 1: Build binary ---
FROM golang:1.26-alpine AS builder

WORKDIR /src

# Download dependencies first for caching
COPY go.mod go.sum ./
RUN go mod download

# Copy source and build noteclaw
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /bin/noteclaw ./cmd/noteclaw

# --- Stage 2: Minimal runtime image ---
FROM alpine:3.20

RUN apk add --no-cache ca-certificates tzdata

WORKDIR /app

# Copy binary from builder
COPY --from=builder /bin/noteclaw /app/noteclaw

# Default data directory inside container
VOLUME ["/data"]

ENV NOTES_DIR=/data
ENV PORT=8000
ENV APP_NAME="NoteDiscovery"

EXPOSE 8000

ENTRYPOINT ["/app/noteclaw"]
