#!/usr/bin/env bash
set -euo pipefail

image="${1:?Usage: smoke-docker.sh IMAGE}"
container=""
volume="$(docker volume create)"
cleanup() {
  result=$?
  if [[ -n "$container" ]]; then
    if [[ "$result" != 0 ]]; then
      docker logs "$container" >&2 || true
    fi
    docker rm -f "$container" >/dev/null || true
  fi
  docker volume rm "$volume" >/dev/null || true
  return "$result"
}
trap cleanup EXIT

start() {
  container="$(docker run -d --read-only --cap-drop ALL \
    --security-opt no-new-privileges:true \
    -v "$volume:/data" -p 127.0.0.1::8080 "$image")"
  endpoint="$(docker port "$container" 8080/tcp)"
  for attempt in {1..20}; do
    if curl --silent --fail --max-time 1 "http://$endpoint/" > /dev/null; then
      return
    fi
    sleep 1
  done
  echo "gocast-tv did not start listening" >&2
  return 1
}

identity_hashes() {
  docker exec "$container" sha256sum /data/identity/cert.pem /data/identity/key.pem
}

start
test "$(docker exec "$container" id -u)" = 10001
curl --silent --show-error --fail "http://$endpoint/" | grep -q 'Chromecast Remote'
test "$(curl --silent --show-error --fail "http://$endpoint/api/devices")" = '[]'
first="$(identity_hashes)"
docker stop "$container" >/dev/null
test "$(docker inspect --format '{{.State.ExitCode}}' "$container")" = 0
docker rm "$container" >/dev/null
container=""

start
test "$(identity_hashes)" = "$first"
