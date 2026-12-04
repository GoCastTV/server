# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.27.4-trixie@sha256:0265811751813d84b20ece57dc7af6c2f9832595c5e8dc3d138f05aca9f9bf28 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
RUN if ! command -v unzip >/dev/null; then \
      apt-get update && apt-get install -y --no-install-recommends unzip && \
      rm -rf /var/lib/apt/lists/*; \
    fi
COPY scripts/generate-proto.sh scripts/
COPY proto/*.proto proto/
RUN bash scripts/generate-proto.sh
COPY . .
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" go build -trimpath -ldflags="-s -w" -o /out/certgen ./cmd/certgen && \
    CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" go build -trimpath -ldflags="-s -w" -o /out/gocast-tv ./cmd/gocast-tv

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
RUN addgroup -S -g 10001 remote && \
    adduser -S -D -H -u 10001 -G remote remote && \
    mkdir -p /data && chown 10001:10001 /data && chmod 0700 /data
COPY --from=builder /out/ /usr/local/bin/
COPY --chmod=755 deploy/entrypoint.sh /usr/local/bin/entrypoint.sh
COPY LICENSE THIRD_PARTY_NOTICES.md /usr/share/licenses/gocast-tv/
COPY proto/LICENSE /usr/share/licenses/gocast-tv/androidtvremote2.txt
COPY licenses/protobuf-go.txt /usr/share/licenses/gocast-tv/protobuf-go.txt
ENV HTTP_ADDR=:8080 DATA_DIR=/data
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
