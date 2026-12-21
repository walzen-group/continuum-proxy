#!/usr/bin/env bash
set -euo pipefail
die() {
    printf 'setup-linux: %s\n' "$*" >&2
    exit 1
}
[[ $# == 1 && $1 == /* && $1 != / ]] || die 'usage: setup-linux.sh /absolute/proxy-root'
root=${1%/}
profile=$root/.nix-profile
command -v nix >/dev/null || die "nix not found on PATH; install Nix before setting up $profile"
[[ $(uname -s) == Linux ]] || die "Linux is required for $profile"
umask 077
mkdir -p -- "$root" || die "cannot create $root"
root=$(cd -- "$root" && pwd -P) || die "cannot open $profile"
[[ $root != / ]] || die "cannot use / as a proxy root"
profile=$root/.nix-profile
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
# build --out-link registers a GC root and switches the link on upgrades.
nix --extra-experimental-features 'nix-command flakes' build \
    --no-update-lock-file --out-link "$profile" .#proxy-profile ||
    die "cannot install $profile"

git=$profile/bin/git
bwrap=$profile/bin/bwrap
"$git" --version || die "cannot run $git"
"$bwrap" --die-with-parent --new-session --unshare-pid --unshare-ipc \
    --proc /proc --dev /dev --tmpfs /tmp --ro-bind /nix/store /nix/store \
    --ro-bind "$root" "$root" --chdir "$root" -- "$git" --version ||
    die "$bwrap namespace check failed running $git"
printf 'Installed %s. Add %s/bin to PATH before starting the proxy.\n' "$profile" "$profile"
