#!/usr/bin/env bash
# Ubuntu 24.04 runner: permit the Nix bwrap executable to create user
# namespaces. The container runs without capabilities, even during setup.
set -euo pipefail
dir=${1:?output directory}
bwrap=$(readlink -e profile-result/bin/bwrap)
if [[ $(sysctl -n kernel.apparmor_restrict_unprivileged_userns) == 1 ]]; then
    printf '%s\n' 'abi <abi/4.0>,' \
        "profile proxy-bwrap $bwrap flags=(unconfined) {" '  userns,' '}' \
        | sudo apparmor_parser -r
fi

# Docker's default AppArmor profile denies mount, even in a child user
# namespace. Use a separate profile for this container only.
printf '%s\n' 'abi <abi/4.0>,' \
    'profile proxy-smoke flags=(unconfined) {' '  userns,' '}' \
    | sudo apparmor_parser -r

# Keep Moby's syscall policy except for namespace and mount operations.
curl -fsSL https://raw.githubusercontent.com/moby/profiles/8c7b0d245fcc96dcb12ded02e1c2a976933cda90/seccomp/default.json -o "$dir/default.json"
echo "3320527d4568265ac97a077609b1bfd4cfd0d789eeb9239b7e094b1526675406  $dir/default.json" | sha256sum -c
jq '.syscalls += [{action:"SCMP_ACT_ALLOW", names:[
    "clone","unshare","mount","pivot_root","umount2","mount_setattr",
    "open_tree","move_mount","fsopen","fsconfig","fsmount"
]}]' "$dir/default.json" >"$dir/proxy.json"
