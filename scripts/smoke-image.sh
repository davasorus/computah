#!/usr/bin/env bash
# Smoke-test a computah container image.
# Usage: scripts/smoke-image.sh <image>
#
# The image must run as a non-root user and support the shell, git, and CA
# certificate operations that agent commands need.
set -euo pipefail

image="${1:?usage: smoke-image.sh <image>}"

echo "== inspect $image"
docker image inspect "$image" >/dev/null

echo "== binary"
docker run --rm --entrypoint /usr/local/bin/computah "$image" version

echo "== non-root user"
uid="$(docker run --rm --entrypoint /bin/bash "$image" -c 'id -u')"
if [[ "$uid" == "0" ]]; then
  echo "image must not run as root" >&2
  exit 1
fi

echo "== shell and tools"
docker run --rm --entrypoint /bin/bash "$image" -c '
  set -euo pipefail
  command -v git
  command -v bash
  test -s /etc/ssl/certs/ca-certificates.crt || test -s /etc/pki/tls/certs/ca-bundle.crt
'

echo "== git works in the mounted workdir"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
# The container runs as uid 1001. mktemp directories are 0700, so grant
# read and traverse access for the non-root user.
chmod 755 "$tmp"
git -C "$tmp" init -q
git -C "$tmp" config user.email smoke@example.com
git -C "$tmp" config user.name Smoke
git -C "$tmp" commit -q --allow-empty -m "chore: smoke"
chmod -R a+rX "$tmp"

echo "== git and computah work in the mounted workdir"
docker run --rm \
  --volume "$tmp:/work" \
  --workdir /work \
  --entrypoint /bin/bash "$image" -c '
    set -euo pipefail
    git config --global --add safe.directory /work
    git status --short
    /usr/local/bin/computah --help >/dev/null
  '

echo "image smoke test passed: $image"
