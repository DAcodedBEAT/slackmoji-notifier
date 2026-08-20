# Build stage
FROM golang:1.26-alpine AS builder

# Install git and SSL certificates
RUN apk update && apk add --no-cache git ca-certificates

# Set the working directory
WORKDIR /app

# Copy module files
COPY go.mod go.sum ./

# Download dependencies
RUN go mod download

# Copy the source code
COPY . .

# Set build-time variables
ARG VERSION
ARG BUILD_DATE

# Build the application
RUN CGO_ENABLED=0 GOOS=linux go build \
    -a -installsuffix cgo \
    -trimpath \
    -ldflags "-s -w -X github.com/particledecay/slackmoji-notifier/pkg/build.Version=${VERSION} -X github.com/particledecay/slackmoji-notifier/pkg/build.Date=${BUILD_DATE}" \
    -o main .

# Final stage
FROM alpine:latest

# Install SSL certificates
RUN apk update && apk add --no-cache ca-certificates

# Set the working directory
WORKDIR /app

# Copy the binary from the build stage
COPY --from=builder /app/main .

# Mount a volume here and set SQLITE_PATH=/data/slackmoji.db to persist
# emoji state across container restarts. Without it, state lives in
# memory and is lost on restart.
VOLUME ["/data"]

# Enable the HTTP health server by default so the HEALTHCHECK below has
# something to hit. Callers can override with -e HEALTH_ADDR= to
# disable, or supply a different address.
ENV HEALTH_ADDR=":8080"
EXPOSE 8080

# /healthz always returns 200 when the process is up (liveness);
# /readyz reflects socket-mode connectivity (readiness). We probe
# /healthz here so a Slack outage doesn't loop-restart the container.
#
# HEALTH_ADDR may be ":8080", "0.0.0.0:8080", "localhost:8080", or
# bare "8080". `${HEALTH_ADDR##*:}` extracts the port in all four
# forms and we probe 127.0.0.1 regardless of bind interface.
#
# If a caller disables the health server via HEALTH_ADDR="", fall
# back to a plain PID-1 check.
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD sh -c 'if [ -n "$HEALTH_ADDR" ]; then wget -qO- "http://127.0.0.1:${HEALTH_ADDR##*:}/healthz" >/dev/null; else kill -0 1; fi'

# Executable
ENTRYPOINT [ "/app/main" ]
CMD [ "listen" ]
