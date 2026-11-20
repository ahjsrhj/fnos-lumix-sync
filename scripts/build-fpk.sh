#!/bin/bash
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
arch=${1:-amd64}
version=${2:-}
case "$arch" in amd64) platform=x86;; arm64) platform=arm;; *) echo "Unsupported architecture: $arch" >&2; exit 1;; esac
command -v go >/dev/null
fnpack_bin=${FNPACK:-fnpack}
command -v "$fnpack_bin" >/dev/null
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
cp -R "$root/packaging/fnos/." "$stage/"
sed -i "s/^platform=.*/platform=$platform/" "$stage/manifest"
if [ -n "$version" ]; then
  case "$version" in v*) version=${version#v};; esac
  sed -i "s/^version=.*/version=$version/" "$stage/manifest"
else
  version=$(sed -n 's/^version=//p' "$stage/manifest")
fi
cd "$root"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags "-X main.version=$version" -o "$stage/app/lumixsync" ./cmd/server
chmod +x "$stage/cmd/main" "$stage/app/lumixsync"
mkdir -p "$root/dist"
cd "$stage"
"$fnpack_bin" build
shopt -s nullglob
packages=(*.fpk)
if [ "${#packages[@]}" -ne 1 ]; then echo "fnpack did not produce exactly one FPK" >&2; exit 1; fi
cp "${packages[0]}" "$root/dist/lumixsync-$arch.fpk"
