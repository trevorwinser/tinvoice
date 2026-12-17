#!/usr/bin/env bash
# Builds the tinvoice program for desktop platforms, for a GitHub Release:
# one archive per platform (tar.gz; zip for Windows) plus SHA256SUMS.
#
#   scripts/build-binaries.sh 1.2.0 dist/
#
# The binary is pure Go (CGO_ENABLED=0), so every platform cross-compiles
# from any machine.
set -euo pipefail

[ $# -eq 2 ] || { echo "usage: $0 VERSION OUT_DIR" >&2; exit 2; }
version=$1
out=$(mkdir -p "$2" && cd "$2" && pwd)
targets="darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

for t in $targets; do
  os=${t%/*}
  arch=${t#*/}
  name="tinvoice_${version}_${os}_${arch}"
  exe=tinvoice
  [ "$os" = windows ] && exe=tinvoice.exe
  mkdir -p "$work/$name"
  echo "building $name"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
    -ldflags "-s -w -X main.version=$version" -o "$work/$name/$exe" ./cmd/tinvoice
  cp README.md CHANGELOG.md "$work/$name/"
  if [ "$os" = windows ]; then
    if command -v zip >/dev/null; then
      (cd "$work" && zip -qr "$out/$name.zip" "$name")
    else
      (cd "$work" && python3 -m zipfile -c "$out/$name.zip" "$name")
    fi
  else
    tar -C "$work" -czf "$out/$name.tar.gz" "$name"
  fi
done

(cd "$out" && sha256sum tinvoice_"${version}"_* > SHA256SUMS)
echo "done:"
ls -l "$out"
