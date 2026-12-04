#!/usr/bin/env bash
set -euo pipefail

version="${1:?Usage: build-release.sh VERSION OUTPUT_DIR}"
output="${2:?Usage: build-release.sh VERSION OUTPUT_DIR}"
mkdir -p "$output"
output="$(cd "$output" && pwd)"
stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT

make proto

archives=()
for os in linux darwin; do
  for arch in amd64 arm64; do
    name="gocast-tv_${version}_${os}_${arch}"
    bundle="$stage/$name"
    mkdir -p "$bundle/licenses"
    for command in certgen gocast-tv; do
      CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build \
        -trimpath -ldflags="-s -w" -o "$bundle/$command" "./cmd/$command"
    done
    cp README.md LICENSE THIRD_PARTY_NOTICES.md "$bundle/"
    cp proto/LICENSE "$bundle/licenses/androidtvremote2.txt"
    cp licenses/protobuf-go.txt "$bundle/licenses/"
    tar -C "$stage" -czf "$output/$name.tar.gz" "$name"
    archives+=("$name.tar.gz")
  done
done

(
  cd "$output"
  if command -v sha256sum >/dev/null; then
    sha256sum "${archives[@]}"
  else
    shasum -a 256 "${archives[@]}"
  fi
) > "$output/SHA256SUMS"
