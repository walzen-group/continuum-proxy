#!/usr/bin/env bash
# Missing Nix must not leave a partially installed root. On a Nix host,
# exercise both checks with the locked profile and the real kernel.
set -euo pipefail
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
if output=$(PATH=/nonexistent "$BASH" scripts/setup-linux.sh "$root/proxy" 2>&1); then
    echo "Setup accepted a host without Nix" >&2
    exit 1
fi
grep -F 'nix' <<<"$output"
test ! -e "$root/proxy"
scripts/setup-linux.sh "$root/proxy"
profile=$root/proxy/.nix-profile
[[ $(readlink -f "$profile") == /nix/store/* ]]
for client in pi vibe claude agy; do test -x "$profile/bin/$client"; done
"$profile/bin/git" --version
