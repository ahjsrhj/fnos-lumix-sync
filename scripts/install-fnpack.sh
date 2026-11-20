#!/bin/bash
set -eu
version=${FNPACK_VERSION:-1.2.3}
dest=${FNPACK:-/usr/local/bin/fnpack}
arch=${1:-amd64}
if [ "$version" != "1.2.3" ]; then echo "Only fnpack 1.2.3 is pinned" >&2; exit 1; fi
case "$arch" in
  amd64) asset=fnpack-1.2.3-linux-amd64; sha256=54b97fa7b70968c4d05c79840f5daeff508957d0bb2062fdb0376d00d9615c93;;
  *) echo "No pinned fnpack $version build for $arch; install it manually and set FNPACK" >&2; exit 1;;
esac
url="https://raw.githubusercontent.com/fnnas-apps/fnpack/7f4828b9f567fa6bac00ac155cf0e372e0e6f62d/archives/$asset"
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp" "$url"
echo "$sha256  $tmp" | sha256sum -c - >/dev/null
chmod +x "$tmp"
"$tmp" --help | grep -q "Version $version"
mkdir -p "$(dirname "$dest")"
cp "$tmp" "$dest"
chmod +x "$dest"
echo "Installed $dest (fnpack $version)"
