#!/bin/sh
# Run the integration test of the VOICEVOX speech adapter.
# Usage: scripts/test-voicevox.sh
# The script starts the pinned engine on a Docker network with no route to
# the internet, and runs the test in a container on that network only. The
# first run pulls the engine image, about 2 GB.
set -eu

root="$(cd "$(dirname "$0")/.." && pwd)"
engine_image="voicevox/voicevox_engine:cpu-0.25.2"
# The digest keeps the tools of the wait loop the same on every run.
test_image="debian:stable-slim@sha256:a64d9dbf633e2a2503afac76be521dc25d9b5765150b30d31a3914d4ae969cab"
name="press-start-voicevox-test-$$"
net="$name"
engine="$name-engine"
runner="$name-test"
tmp="$(mktemp -d)"

cleanup() {
  docker rm -f "$engine" "$runner" >/dev/null 2>&1 || true
  docker network rm "$net" >/dev/null 2>&1 || true
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

docker network create --internal "$net" >/dev/null
if [ "$(docker network inspect --format '{{.Internal}}' "$net")" != "true" ]; then
  echo "error: network $net is not internal" >&2
  exit 1
fi

docker run --detach --name "$engine" --network "$net" --network-alias voicevox "$engine_image" >/dev/null

# The test binary runs in a Linux container of the architecture of the
# Docker server.
arch="$(docker version --format '{{.Server.Arch}}')"
(cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -tags integration \
  -o "$tmp/voicevox.test" ./internal/platform/voicevox)

# The host has no route to the internal network, so a container on that
# network waits for /version.
echo "waiting for the engine"
docker run --rm --network "$net" "$test_image" bash -c '
  for i in $(seq 1 120); do
    if (exec 3<>/dev/tcp/voicevox/50021 &&
      printf "GET /version HTTP/1.0\r\nHost: voicevox\r\n\r\n" >&3 &&
      head -n 1 <&3) 2>/dev/null | grep -q " 200 "; then
      exit 0
    fi
    sleep 1
  done
  echo "error: the engine did not answer /version" >&2
  exit 1
'

docker create --name "$runner" --network "$net" \
  --env PRESS_START_VOICEVOX_TEST_URL=http://voicevox:50021 \
  "$test_image" /voicevox.test -test.v >/dev/null
docker cp "$tmp/voicevox.test" "$runner:/voicevox.test" >/dev/null
docker start --attach "$runner"
