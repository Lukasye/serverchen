# Compile on the runner's native platform and cross-compile for the target: no emulation, fast.
FROM --platform=$BUILDPLATFORM golang:1-alpine AS build
WORKDIR /src
COPY go.mod main.go LICENSE ./
COPY internal ./internal
ARG TARGETOS TARGETARCH TARGETVARIANT
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags="-s -w" -o /out/serverchen .
# /data is world-writable so any PUID can write the data volume; /tmp holds uploads while they are unpacked.
RUN mkdir -p /out/site /out/data /out/tmp && chmod 1777 /out/data /out/tmp && chown 65532:65532 /out/site
# The binary contains the Go standard library, whose license requires its notice to ship along.
RUN mkdir -p /out/licenses && cp LICENSE /out/licenses/serverchen.txt && cp "$(go env GOROOT)/LICENSE" /out/licenses/go.txt

FROM scratch
COPY --from=build /out/ /
# The authorities to trust in HTTPS connections to an AI provider.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
ENV SITE_DIR=/site SITE_PORT=8080 ADMIN_HOST=0.0.0.0 ADMIN_PORT=9090 \
    STATS_FILE=/data/stats.json SETTINGS_FILE=/data/settings.json USERS_FILE=/data/users.json VERSIONS_DIR=/data/versions AI_DIR=/data/ai \
    OLLAMA_URL=http://host.docker.internal:11434
USER 65532:65532
EXPOSE 8080 9090
ENTRYPOINT ["/serverchen"]
