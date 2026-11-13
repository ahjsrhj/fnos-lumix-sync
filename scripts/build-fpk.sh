#!/bin/bash
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
arch=${1:-amd64}
case "$arch" in amd64) platform=x86;; arm64) platform=arm;; *) echo "Unsupported architecture: $arch" >&2; exit 1;; esac
command -v go >/dev/null
command -v fnpack >/dev/null
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
cp -R "$root/packaging/fnos/." "$stage/"
sed -i "s/^platform=.*/platform=$platform/" "$stage/manifest"
cd "$root"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$stage/app/lumixsync" ./cmd/server
chmod +x "$stage/cmd/main" "$stage/app/lumixsync"
mkdir -p "$root/dist"
cd "$stage"
fnpack build
shopt -s nullglob
packages=(*.fpk)
if [ "${#packages[@]}" -ne 1 ]; then echo "fnpack did not produce exactly one FPK" >&2; exit 1; fi
cp "${packages[0]}" "$root/dist/lumixsync-$arch.fpk"
