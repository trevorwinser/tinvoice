#!/usr/bin/env bash
# Smoke-test a tinvoice image: it starts with a fresh volume, runs as the
# TrueNAS apps user, becomes healthy, serves /healthz, and stays small.
#
#   scripts/smoke-image.sh <image>
set -euo pipefail

image=${1:?usage: smoke-image.sh <image>}
name="tinvoice-smoke-$$"
volume="tinvoice-smoke-$$"
max_mb=30

cleanup() {
  docker rm -f "$name" >/dev/null 2>&1 || true
  docker volume rm "$volume" >/dev/null 2>&1 || true
}
trap cleanup EXIT

fail() {
  echo "FAIL: $*" >&2
  echo "--- container logs ---" >&2
  docker logs "$name" >&2 2>&1 || true
  exit 1
}

size_bytes=$(docker image inspect "$image" --format '{{.Size}}')
size_mb=$(( size_bytes / 1024 / 1024 ))
echo "image size: ${size_mb} MB (limit ${max_mb} MB)"
[ "$size_mb" -lt "$max_mb" ] || fail "image is ${size_mb} MB"

user=$(docker image inspect "$image" --format '{{.Config.User}}')
[ "$user" = "568:568" ] || fail "image runs as '$user', want 568:568"

docker volume create "$volume" >/dev/null
docker run -d --name "$name" -p 127.0.0.1::8080 -v "$volume:/data" "$image" >/dev/null
port=$(docker port "$name" 8080/tcp | head -n1 | sed 's/.*://')

echo -n "waiting for healthy"
for _ in $(seq 1 30); do
  status=$(docker inspect "$name" --format '{{.State.Health.Status}}' 2>/dev/null || echo missing)
  [ "$status" = "healthy" ] && break
  [ "$(docker inspect "$name" --format '{{.State.Running}}')" = "true" ] || fail "container exited"
  echo -n "."
  sleep 2
done
echo
[ "$status" = "healthy" ] || fail "health status is '$status'"

body=$(curl -fsS "http://127.0.0.1:${port}/healthz") || fail "GET /healthz failed"
[ "$body" = "ok" ] || fail "/healthz returned '$body'"

version=$(docker run --rm "$image" version)
echo "version: $version"

logs=$(docker logs "$name" 2>&1)
grep -q '"msg":"database ready"' <<<"$logs" || fail "no 'database ready' log line"

echo "PASS: $image"
