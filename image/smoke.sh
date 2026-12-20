#!/usr/bin/env bash
# Start the actual entrypoint on a new anonymous volume. No network or
# package installation is available to the proxy or its sandboxed child.
set -euo pipefail
image=${1:?image}
commit=${2:?commit}
variant=${3:?public or local}
shift 3
container=$(docker run --detach --network none "$@" "$image")
trap 'docker logs "$container"; docker rm -fv "$container" >/dev/null' EXIT

# Wait for the supervisor's namespace check, not merely a running init.
for attempt in {1..30}; do
    if docker logs "$container" 2>&1 | grep -q 'waiting for pairing'; then break; fi
    test "$(docker inspect -f '{{.State.Running}}' "$container")" = true
    sleep 1
done
docker logs "$container" 2>&1 | grep -q 'waiting for pairing'
docker exec -i "$container" bash -seu -- "$commit" "$variant" <<'CHECK'
set -o pipefail
test "$(id -u)" != 0
test ! -e "$CONTINUUM_ROOT/proxy.toml"
test -w "$CONTINUUM_ROOT"
for tool in continuum-proxy continuum-proxy-supervisor continuum-sandbox continuum \
    bwrap git mutagen rg socat tini jq curl ssh rsync env bash zsh node pi vibe; do
    command -v "$tool"
done
clients="pi vibe"
case $2 in
    public)
        if command -v agy || command -v claude; then exit 1; fi
        ;;
    local) clients+=" agy claude" ;;
    *) exit 1 ;;
esac
continuum-proxy probe | tee /dev/stderr | jq -e --arg sha "$1" '.commit == $sha'
mkdir -p state/proxy work
echo private >state/proxy/hidden
echo visible >work/input
test -r state/proxy/hidden
jq -n --arg root "$CONTINUUM_ROOT" '{root:$root, work_folder:($root+"/work")}' >sandbox.json
continuum-sandbox --settings sandbox.json -- bash -euc '
    test "$(cat input)" = visible
    test ! -r ../state/proxy/hidden
    echo ok >output
    command -v continuum
    export HOME=$PWD
    git --version
    mutagen version
    for client in "$@"; do
        timeout 30 "$client" --version
    done
' smoke $clients
test "$(cat work/output)" = ok
CHECK
docker stop --time 10 "$container" >/dev/null
test "$(docker inspect -f '{{.State.ExitCode}}' "$container")" = 0
