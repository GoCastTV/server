#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: install.sh [options]
  --dir <path>       target directory (default ".")
  --discovery        include compose.discovery.yaml
  --autoupdate       include compose.autoupdate.yaml
  --ref <ref>        git ref to download from (default "main")
  --env              create .env from example.env if it does not exist
  --bind-ip <ip>     write GOCAST_TV_BIND_IP=<ip> in .env (implies --env)
  --no-start         download/write files only, do not run compose
  --base-url <url>   override the download base (advanced/testing)
  -h, --help         show usage
EOF
}

die() {
  echo "error: $*" >&2
  exit 1
}

usage_error() {
  echo "error: $*" >&2
  usage >&2
  exit 2
}

valid_ipv4() {
  local ip="$1"
  local dots parts part
  case "$ip" in
    *[!0-9.]*) return 1 ;;
  esac
  dots="${ip//[^.]/}"
  [ "${#dots}" -eq 3 ] || return 1
  local IFS=.
  # shellcheck disable=SC2206
  parts=($ip)
  [ "${#parts[@]}" -eq 4 ] || return 1
  for part in "${parts[@]}"; do
    case "$part" in
      ''|*[!0-9]*) return 1 ;;
    esac
    part="${part#"${part%%[!0]*}"}"
    [ -n "$part" ] || part=0
    [ "${#part}" -le 3 ] || return 1
    [ "$part" -le 255 ] || return 1
  done
  return 0
}

version_ge() {
  case "$1" in ''|*[!0-9]*) return 1 ;; esac
  case "$2" in ''|*[!0-9]*) return 1 ;; esac
  if [ "$1" -gt "$3" ]; then
    return 0
  fi
  if [ "$1" -lt "$3" ]; then
    return 1
  fi
  [ "$2" -ge "$4" ]
}

require_docker() {
  if ! command -v docker >/dev/null 2>&1; then
    echo "error: docker is required but was not found on PATH" >&2
    echo "install Docker Engine: https://docs.docker.com/engine/install/" >&2
    exit 1
  fi

  local raw version major minor
  raw=""
  if ! raw="$(docker compose version --short 2>/dev/null)" || [ -z "$raw" ]; then
    raw="$(docker compose version 2>/dev/null || true)"
  fi
  version="$(printf '%s\n' "$raw" | awk '
    {
      for (i = 1; i <= NF; i++) {
        t = $i
        sub(/^[vV]/, "", t)
        if (t ~ /^[0-9]+\.[0-9]+/) { print t; exit }
      }
    }')"

  if [ -z "$version" ]; then
    echo "error: docker compose v2.24+ is required (could not determine the installed version)" >&2
    echo "check with: docker compose version" >&2
    exit 1
  fi

  major="${version%%.*}"
  minor="${version#*.}"
  minor="${minor%%.*}"

  if ! version_ge "$major" "$minor" 2 24; then
    echo "error: docker compose v2.24+ is required (found v$version)" >&2
    exit 1
  fi
}

fetch() {
  local url="$1" dest="$2" tmp
  if ! command -v curl >/dev/null 2>&1; then
    die "curl is required to download the Compose files"
  fi
  tmp="$(mktemp "$dir/.install.XXXXXX")"
  if ! curl -fsSL "$url" -o "$tmp"; then
    rm -f "$tmp"
    die "failed to download $url"
  fi
  mv "$tmp" "$dest"
}

set_env_value() {
  local file="$1" key="$2" value="$3" tmp
  tmp="$(mktemp "${file}.XXXXXX")"
  if ! awk -v key="$key" -v value="$value" '
    BEGIN { done = 0 }
    $0 ~ ("^[[:space:]]*" key "=") {
      if (!done) { print key "=" value; done = 1 }
      next
    }
    { print }
    END { if (!done) print key "=" value }
  ' "$file" > "$tmp"; then
    rm -f "$tmp"
    die "failed to update $key in $file"
  fi
  mv "$tmp" "$file"
}

env_has_key() {
  local file="$1" key="$2"
  [ -f "$file" ] || return 1
  awk -v key="$key" '
    $0 ~ ("^[[:space:]]*" key "=") { found = 1; exit }
    END { exit(found ? 0 : 1) }
  ' "$file"
}

active_unix_socket() {
  local host
  host="$(docker context inspect --format '{{.Endpoints.docker.Host}}' 2>/dev/null || true)"
  [ -n "$host" ] || host="${DOCKER_HOST:-}"
  case "$host" in
    unix://*) printf '%s\n' "${host#unix://}" ;;
    *) return 1 ;;
  esac
}

ensure_env() {
  if [ "$env_ready" -eq 1 ]; then
    return 0
  fi
  if [ -e "$dir/.env" ]; then
    echo "keeping existing .env in $dir_real"
  else
    fetch "$base_url/example.env" "$dir/.env"
    echo "wrote .env to $dir_real"
  fi
  env_ready=1
}

dir="."
discovery=0
autoupdate=0
ref="main"
create_env=0
bind_ip=""
no_start=0
base_url=""
env_ready=0

while [ "$#" -gt 0 ]; do
  case "$1" in
    --dir)
      [ "$#" -ge 2 ] || usage_error "--dir requires a value"
      dir="$2"
      shift 2
      ;;
    --discovery)
      discovery=1
      shift
      ;;
    --autoupdate)
      autoupdate=1
      shift
      ;;
    --ref)
      [ "$#" -ge 2 ] || usage_error "--ref requires a value"
      ref="$2"
      shift 2
      ;;
    --env)
      create_env=1
      shift
      ;;
    --bind-ip)
      [ "$#" -ge 2 ] || usage_error "--bind-ip requires a value"
      bind_ip="$2"
      create_env=1
      shift 2
      ;;
    --no-start)
      no_start=1
      shift
      ;;
    --base-url)
      [ "$#" -ge 2 ] || usage_error "--base-url requires a value"
      base_url="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      usage_error "unknown option: $1"
      ;;
  esac
done

[ -n "$dir" ] || usage_error "--dir must not be empty"
[ -n "$ref" ] || usage_error "--ref must not be empty"

if [ -n "$bind_ip" ] && ! valid_ipv4 "$bind_ip"; then
  usage_error "invalid IPv4 address for --bind-ip: $bind_ip"
fi

if [ -z "$base_url" ]; then
  base_url="https://raw.githubusercontent.com/lucasmenendez/gocast-tv/$ref"
fi
while [ "${base_url%/}" != "$base_url" ]; do
  base_url="${base_url%/}"
done

require_docker

mkdir -p "$dir"
dir_real="$(cd -- "$dir" && pwd)"

if [ "$discovery" -eq 1 ] && [ "$(uname -s)" = "Darwin" ]; then
  echo "warning: discovery uses host networking; Docker Desktop on macOS cannot reach LAN devices, run this on the Linux host instead" >&2
fi

names=(compose.yaml)
if [ "$discovery" -eq 1 ]; then
  names+=(compose.discovery.yaml)
fi
if [ "$autoupdate" -eq 1 ]; then
  names+=(compose.autoupdate.yaml)
fi

for name in "${names[@]}"; do
  target="$dir/$name"
  if [ -e "$target" ]; then
    echo "keeping existing $name in $dir_real"
  else
    fetch "$base_url/$name" "$target"
    echo "wrote $name to $dir_real"
  fi
done

if [ "$create_env" -eq 1 ]; then
  ensure_env
fi

if [ -n "$bind_ip" ]; then
  set_env_value "$dir/.env" GOCAST_TV_BIND_IP "$bind_ip"
  echo "set GOCAST_TV_BIND_IP=$bind_ip in $dir_real/.env"
fi

if [ "$autoupdate" -eq 1 ]; then
  socket="$(active_unix_socket || true)"
  if [ -z "$socket" ]; then
    echo "warning: Watchtower needs a local Docker Unix socket; not setting DOCKER_SOCKET" >&2
  elif [ "$socket" = "/var/run/docker.sock" ]; then
    :
  else
    ensure_env
    if env_has_key "$dir/.env" DOCKER_SOCKET; then
      echo "keeping existing DOCKER_SOCKET in $dir_real/.env"
    else
      set_env_value "$dir/.env" DOCKER_SOCKET "$socket"
      echo "set DOCKER_SOCKET=$socket in $dir_real/.env"
    fi
  fi
fi

compose_args=()
display_args=""
for name in "${names[@]}"; do
  compose_args+=(-f "$name")
  display_args="$display_args -f $name"
done
display_args="${display_args# }"

if [ "$no_start" -eq 1 ]; then
  echo "download complete in $dir_real"
  echo "start it with:"
  echo "  cd '$dir_real' && docker compose $display_args up -d"
  exit 0
fi

( cd -- "$dir" && docker compose "${compose_args[@]}" up -d )

bind_host="127.0.0.1"
if [ -f "$dir/.env" ]; then
  env_ip="$(awk -F'=' '
    $1 == "GOCAST_TV_BIND_IP" { sub(/^[^=]*=/, ""); print; exit }
  ' "$dir/.env")"
  env_ip="${env_ip%\"}"
  env_ip="${env_ip#\"}"
  case "$env_ip" in
    ''|*[!0-9.]*) ;;
    *) bind_host="$env_ip" ;;
  esac
fi

echo "gocast-tv is starting at http://$bind_host:8080/"
echo "follow the logs with:"
echo "  cd '$dir_real' && docker compose $display_args logs -f"
