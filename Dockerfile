# Build-Stage
FROM golang:1.27.4-alpine AS builder
WORKDIR /app
# Docker BuildKit Caching for Go modules (gomod-cache) and build (gocache), see https://medium.com/@marcin.niemira/optimise-docker-build-for-go-c03d6eb8b4b
ENV GOCACHE=/go-cache
ENV GOMODCACHE=/gomod-cache
# copy source files
COPY ./src/go/ . 
# build
# Statically linked binary
RUN --mount=type=cache,target=/gomod-cache --mount=type=cache,target=/go-cache \
   CGO_ENABLED=0 go build -ldflags="-s -w" -o app .

# Keep the app account and Alpine's CA paths available in the empty runtime image.
RUN addgroup -S app && adduser -S -H app -G app \
   && mkdir -p /runtime/etc/ssl/certs \
   && cp /etc/passwd /etc/group /runtime/etc/ \
   && cp /etc/ssl/certs/ca-certificates.crt /runtime/etc/ssl/certs/ \
   && ln -s certs/ca-certificates.crt /runtime/etc/ssl/cert.pem

# Runtime-Stage
FROM scratch
WORKDIR /app
COPY --from=builder /runtime/ /
COPY --from=builder /app/app .

USER app

EXPOSE 8080

# Healthcheck, 1 time per day, timeout 10s, start after 30s, 1 retry
HEALTHCHECK --interval=86400s --timeout=10s --start-period=30s --retries=1 \
  CMD ["/app/app", "healthcheck", "http://localhost:8080/health"]

ENTRYPOINT ["./app"]
