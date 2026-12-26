#!/bin/sh
# Extract the pinned sans-I/O HTTP codecs next to this script. Never edit
# Blood's shared package cache or the installed compiler.
set -eu
cd "$(dirname "$0")/.."
blood pkg fetch
rev=f3fc22cb0beab5bef698feaf274a7d472deb61af
cache=${BLOOD_PKG_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/blood/v1/pkgs}
tmp=$(mktemp -d http/.prepare.XXXXXXXX)
trap 'rm -rf "$tmp"' EXIT

# The Redis dependency already fetched this commit. Fall back to a shallow
# fetch if the package cache was populated without its Git mirror.
repo="$tmp/upstream"
for mirror in "$cache"/git/*.git; do
    if git -C "$mirror" cat-file -e "$rev^{commit}" 2>/dev/null; then
        repo=$mirror
        break
    fi
done
if [ ! -d "$repo" ]; then
    git init -q --bare "$repo"
    git -C "$repo" fetch -q --depth=1 https://github.com/anomalyco/blood.git "$rev"
fi
src() { git -C "$repo" cat-file blob "$rev:pkg/http/$1.blood"; }

mkdir "$tmp/generated"
for file in http h1/chunked h2/fields h2/h2 h2/hpack h2/recv h2/send; do
    src "$file" > "$tmp/generated/${file##*/}.blood"
done
# Only the shared types, status helpers, limits and date formatter are
# needed from the client, socket server and static file handler.
{
    echo 'namespace http'
    src client/client | sed -n '23,41p;54,64p;205,210p'
    src h1/fetch | sed -n '24p'
    src h1/conn | sed -n '228p'
    src h1/response | sed -n '97,144p;591,592p'
    src server/static | sed -n '162,167p'
} > "$tmp/generated/compat.blood"

export LC_ALL=C
cat "$tmp"/generated/*.blood > "$tmp/source"
echo "6d4f963c848ea28720dd12c6f0839baf381adb671f75e72fe3be55eedb0d4db7  $tmp/source" | sha256sum -c -
git apply --no-index --directory="$tmp/generated" http/target.patch
mkdir -p http/generated
mv "$tmp"/generated/*.blood http/generated/
