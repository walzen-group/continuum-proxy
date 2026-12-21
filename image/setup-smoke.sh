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
# A broken namespace must fail setup even when Git works on the host.
# Use a scratch profile so this check cannot alter the runner's Nix store.
mkdir -p "$root/stub/bin"
ln -s "$(command -v git)" "$root/stub/bin/git"
ln -s "$(type -P false)" "$root/stub/bin/bwrap"
cat >"$root/stub/nix" <<'STUB'
#!/usr/bin/env bash
set -eu
while [[ $1 != --out-link ]]; do shift; done
ln -s "${0%/*}" "$2"
STUB
chmod +x "$root/stub/nix"
if output=$(PATH="$root/stub:$PATH" scripts/setup-linux.sh "$root/blocked" 2>&1); then
    echo 'Setup accepted a failed namespace check' >&2
    exit 1
fi
grep -F "$root/blocked/.nix-profile/bin/bwrap namespace check failed" <<<"$output"
scripts/setup-linux.sh "$root/proxy"
profile=$root/proxy/.nix-profile
[[ $(readlink -f "$profile") == /nix/store/* ]]
for client in pi vibe claude agy; do test -x "$profile/bin/$client"; done
"$profile/bin/git" --version
