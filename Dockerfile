# Multi-stage build for ultra-small, secure production image
FROM golang:1.26-alpine AS builder

WORKDIR /app

# Install git and ca-certificates
RUN apk add --no-cache git ca-certificates

# Cache dependencies
COPY go.mod go.sum ./
RUN go mod download

# Copy source code and build statically
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o anthology-dav .

# Final minimal scratch/alpine runtime image
FROM alpine:3.20

WORKDIR /app

# yt-dlp is the YouTube search/stream extractor. Node.js is used by yt-dlp's
# JavaScript challenge support. Build any Python extensions, then remove toolchain.
RUN apk add --no-cache ca-certificates tzdata python3 py3-pip nodejs && \
    apk add --no-cache --virtual .yt-dlp-build-deps build-base python3-dev musl-dev && \
    python3 -m pip install --break-system-packages --no-cache-dir yt-dlp && \
    apk del .yt-dlp-build-deps

COPY --from=builder /app/anthology-dav /app/anthology-dav

# Expose standard port
EXPOSE 8085

ENV PORT=8085

CMD ["/app/anthology-dav"]
