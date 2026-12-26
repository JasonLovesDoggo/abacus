#!/bin/sh
set -eu
version=0.0.23
sha=22bc7b4896607dfc0d69dab91db54416b94367b81646e77d12054f682866ec9a
dest=${1:?installation directory required}
mkdir -p "$dest"
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
curl --fail --silent --show-error --location --retry 3 \
    "https://github.com/anomalyco/blood/releases/download/v$version/blood-$version-linux-x86_64.tar.gz" -o "$tmp"
echo "$sha  $tmp" | sha256sum --check -
tar -xzf "$tmp" -C "$dest"
"$dest/blood" --version
