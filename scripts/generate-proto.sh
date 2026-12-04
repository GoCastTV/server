#!/usr/bin/env bash
set -euo pipefail

protoc_version=33.2
plugin_version=v1.36.11
tools="$(mktemp -d)"
trap 'rm -rf "$tools"' EXIT

if [[ "$(protoc --version 2>/dev/null || true)" != "libprotoc $protoc_version" ]]; then
  case "$(uname -s):$(uname -m)" in
    Linux:x86_64)
      platform=linux-x86_64
      digest=b24b53f87c151bfd48b112fe4c3a6e6574e5198874f38036aff41df3456b8caf
      ;;
    Linux:aarch64|Linux:arm64)
      platform=linux-aarch_64
      digest=706662a332683aa2fffe1c4ea61588279d31679cd42d91c7d60a69651768edb8
      ;;
    Darwin:x86_64)
      platform=osx-x86_64
      digest=dba51cfcc85076d56e7de01a647865c5a7f995c3dce427d5215b53e50b7be43f
      ;;
    Darwin:arm64)
      platform=osx-aarch_64
      digest=5be1427127788c9f7dd7d606c3e69843dd3587327dea993917ffcb77e7234b44
      ;;
    *)
      echo "Install protoc $protoc_version on this platform and run make proto again." >&2
      exit 1
      ;;
  esac

  archive="$tools/protoc.zip"
  curl --fail --silent --show-error --location --retry 3 \
    "https://github.com/protocolbuffers/protobuf/releases/download/v$protoc_version/protoc-$protoc_version-$platform.zip" \
    --output "$archive"
  if command -v sha256sum >/dev/null; then
    printf '%s  %s\n' "$digest" "$archive" | sha256sum -c -
  else
    printf '%s  %s\n' "$digest" "$archive" | shasum -a 256 -c -
  fi
  unzip -q "$archive" -d "$tools"
fi

export PATH="$tools/bin:$PATH"
if [[ "$(protoc-gen-go --version 2>/dev/null || true)" != "protoc-gen-go $plugin_version" ]]; then
  GOBIN="$tools/bin" go install "google.golang.org/protobuf/cmd/protoc-gen-go@$plugin_version"
fi

mkdir -p internal/remote/protocol
protoc -I proto --go_out=internal/remote/protocol --go_opt=paths=source_relative proto/*.proto
