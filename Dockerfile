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
FROM alpine:3.22

WORKDIR /app

# yt-dlp needs its EJS challenge scripts and Node.js 22+ to extract current
# YouTube streams. The [default] extra installs the matching yt-dlp-ejs package.
RUN apk add --no-cache ca-certificates tzdata python3 py3-pip nodejs && \
    apk add --no-cache --virtual .yt-dlp-build-deps build-base python3-dev musl-dev && \
    node -e 'if (Number(process.versions.node.split(".")[0]) < 22) process.exit(1)' && \
    python3 -m pip install --break-system-packages --no-cache-dir "yt-dlp[default]" && \
    yt-dlp --version && \
    apk del .yt-dlp-build-deps

COPY --from=builder /app/anthology-dav /app/anthology-dav

# Expose standard port
EXPOSE 8085

# Keep this in sync with EXPOSE and the Vercel service's HTTP port. Vercel may
# override PORT at runtime; main.go binds to the supplied value.
ENV PORT=8085

CMD ["/app/anthology-dav"]
