# mediahub Go server: one static binary on a small Alpine base. The web UI (web/dist, built with npm and committed) is embedded.
# ffmpeg: web playback remux, embedded subtitles, subtitle timing; curl: Hanime1 (refuses Go's TLS fingerprint, serves curl).
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY third_party ./third_party
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/mediahub ./cmd/mediahub

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata ffmpeg curl && adduser -D -u 1000 mediahub \
    && mkdir -p /data /cache /updates && chown mediahub /data /cache /updates
COPY --from=build /out/mediahub /usr/local/bin/mediahub
USER mediahub
ENV HOST=0.0.0.0 PORT=8793 DATA_DIR=/data CACHE_DIR=/cache UPDATES_DIR=/updates TZ=Asia/Shanghai
EXPOSE 8793
VOLUME ["/data", "/cache", "/updates"]
HEALTHCHECK --interval=30s --timeout=5s CMD wget -qO- http://127.0.0.1:8793/health >/dev/null || exit 1
ENTRYPOINT ["/usr/local/bin/mediahub"]
