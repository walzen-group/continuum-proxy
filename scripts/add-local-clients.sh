#!/usr/bin/env bash
# Add vendor binaries to a local image only. Never push or export the result.
set -euo pipefail
base=${1:?usage: add-local-clients.sh IMAGE [LOCAL-TAG]}
tag=${2:-continuum-proxy:local}
[[ $base != "$tag" ]] || { echo 'Choose a distinct local tag' >&2; exit 1; }
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
nixcmd=(nix --extra-experimental-features 'nix-command flakes')
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
"${nixcmd[@]}" build --no-update-lock-file .#proxy-vendors -o "$tmp/vendors"
vendors=$(readlink -e "$tmp/vendors")
"${nixcmd[@]}" path-info --recursive "$vendors" >"$tmp/closure"

# Copy just the missing store paths into a stopped container, outside the
# Docker build cache. Store paths keep working inside the agent sandbox.
docker run --rm --network none --entrypoint /sw/bin/bash "$base" \
    -c 'printf "%s\n" /nix/store/*' >"$tmp/installed"
grep -vxFf "$tmp/installed" "$tmp/closure" >"$tmp/missing"
container=$(docker create "$base")
trap 'docker rm -v "$container" >/dev/null; rm -rf "$tmp"' EXIT
tar --owner=0 --group=0 -cf - -T "$tmp/missing" | docker cp - "$container:/"
path=$(docker inspect --format '{{json .Config.Env}}' "$container" | jq -er '.[] | select(startswith("PATH=")) | ltrimstr("PATH=")')
docker commit --change "ENV PATH=$vendors/bin:$path" "$container" "$tag"
printf 'Local image: %s. Do not redistribute this image.\n' "$tag"
