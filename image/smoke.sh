#!/usr/bin/env bash
# Neither smoke volume becomes part of the published image or a cache.
set -euo pipefail
image=${1:?image}
commit=${2:?commit}
shift 2
cleanup() {
    docker logs "$container"
    docker rm -fv "$container" >/dev/null
}
container=$(docker run --detach --network none "$@" "$image")
trap cleanup EXIT

# Wait for the supervisor's namespace check, not merely a running init.
for attempt in {1..30}; do
    if docker logs "$container" 2>&1 | grep -q 'waiting for pairing'; then break; fi
    test "$(docker inspect -f '{{.State.Running}}' "$container")" = true
    sleep 1
done
docker logs "$container" 2>&1 | grep -q 'waiting for pairing'
docker exec -i "$container" bash -seu -- "$commit" <<'CHECK'
set -o pipefail
test "$(id -u)" = 1000
test ! -e "$CONTINUUM_ROOT/proxy.toml"
test -w "$CONTINUUM_ROOT"
for tool in continuum-proxy continuum-proxy-supervisor continuum-sandbox continuum \
    bwrap git mutagen rg fd socat tini jq curl ssh rsync env bash zsh node npm \
    ps grep sed tar gzip find diff which rtk nix-ld; do
    command -v "$tool"
done
test -x "$NIX_LD"
test -r "$CONTINUUM_HOOKS/pi/continuum-paths.ts"
for client in claude agy pi vibe vibe-acp; do
    if command -v "$client"; then exit 1; fi
done
continuum-proxy probe | tee /dev/stderr | jq -e --arg sha "$1" '
    .commit == $sha and (.available_functions | contains(["harness_install","harness_update"]))'
continuum-proxy harness list --json | tee /dev/stderr | jq -e '
    (map(.Name) | sort) == ["agy","claude","pi","vibe"] and all(.[]; .Installed == false)'
mkdir -p state/proxy work harnesses
echo private >state/proxy/hidden
echo visible >work/input
test -r state/proxy/hidden
jq -n --arg root "$CONTINUUM_ROOT" '{root:$root, work_folder:($root+"/work")}' >sandbox.json
continuum-sandbox --settings sandbox.json -- bash -euc '
    test "$(cat input)" = visible
    test ! -r ../state/proxy/hidden
    if touch ../harnesses/replace; then exit 1; fi
    echo ok >output
    command -v continuum
    export HOME=$PWD
    git --version
    mutagen version
'
test "$(cat work/output)" = ok
if continuum-sandbox --settings sandbox.json --write "$CONTINUUM_ROOT/harnesses" -- true; then exit 1; fi
CHECK
docker stop --time 10 "$container" >/dev/null
test "$(docker inspect -f '{{.State.ExitCode}}' "$container")" = 0
cleanup
trap - EXIT

echo 'Offline checks passed. Installing clients on a new throwaway volume.'
# Only the installer uses the job's read-only GitHub API token. The
# manager omits it from child environments, downloads and wrappers.
docker run --rm -i --env GITHUB_TOKEN "$@" --entrypoint /sw/bin/bash "$image" -seu <<'ONLINE'
set -o pipefail
mkdir work
jq -n --arg root "$CONTINUUM_ROOT" '{root:$root, work_folder:($root+"/work")}' >sandbox.json
versions() {
    for client in claude agy pi vibe; do
        continuum-sandbox --settings sandbox.json -- bash -euc '
            export HOME=$PWD
            timeout 45 "$1" --version
        ' smoke "$CONTINUUM_ROOT/harnesses/bin/$client"
    done
}
continuum-proxy harness install all
versions
continuum-proxy harness update
continuum-proxy harness list --json | tee /dev/stderr | jq -e 'length == 4 and all(.[]; .Installed)'
versions
ONLINE
