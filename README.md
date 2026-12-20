# Continuum proxy

A paired machine runs agents in its own checkouts. Main keeps the task queue,
room log and assignments. Pairing a machine does not grant project access.

The first release, v0.1.0, contains the [Go protocol package](protocol/v1)
and [example exchanges](protocol/v1/testdata). It does not include executables.

## Commands

| Command | Purpose |
| --- | --- |
| `continuum-proxy` | Pair the machine, run sessions and request work. |
| `continuum` | Forward a session's CLI requests to Main. |
| `continuum-sandbox` | Launch agents with local file access limits. |
| `continuum-proxy-supervisor` | Install updates and roll back failed probes. |

## Install on Linux

Choose a dedicated directory for the proxy. Nix links the tools into that
directory from the host store. The Linux archive supplies the proxy binaries
separately.

1. From this checkout, install the tools and check bubblewrap.

   ```sh
   scripts/setup-linux.sh "$HOME/continuum-proxy"
   ```

   Expect Git to print its version both outside and inside the sandbox.
   If the namespace check fails, check the host policy for the bwrap path in
   the error before you start the proxy.

2. Put the profile and unpacked binaries on PATH in the supervisor's shell.
   This example uses an archive unpacked under $HOME/proxy-bin.

   ```sh
   export PATH="$HOME/continuum-proxy/.nix-profile/bin:$HOME/proxy-bin:$PATH"
   ```

3. Start the supervisor.

   ```sh
   continuum-proxy-supervisor --mode proxy --root "$HOME/continuum-proxy"
   ```

   On a new root, expect a message asking you to pair the proxy.

## Add local clients to the Docker image

The public image includes pi and Vibe. To use Claude Code and agy, build
a local image before the first start. Keep that image on your machine.
Do not publish it or upload its layers to a shared cache.

1. Load the Linux amd64 image from the matching release.

   ```sh
   docker load -i continuum-proxy-image-linux-amd64.tar.gz
   ```

   Expect the tag to be proxy: followed by the full release commit.

2. From the checkout at that commit, add the pinned clients.

   ```sh
   scripts/add-local-clients.sh "proxy:$(git rev-parse HEAD)"
   ```

   Expect the local tag continuum-proxy:local. The script uses Nix, Docker,
   GNU tar and jq. It downloads the clients during the build.

3. Mount a named volume at /var/lib/continuum-proxy. Use a container policy
   that permits bubblewrap to create namespaces and mounts as an unprivileged
   user. See [the Ubuntu runner policy](image/namespace-policy.sh) and
   [the launch flags](.github/workflows/ci.yml) for the CI example.

   The supervisor checks the sandbox before it waits for pairing. If Docker
   blocks the check, the supervisor exits.

## Check the protocol locally

Use Go 1.24 or later. From the repository root, run:

```sh
go test -v ./...
```

Expect `PASS` and an `ok` line for `protocol/v1`. The tests run offline after
Go downloads the public dependencies.

## Use the examples

Import `github.com/walzen-group/continuum-proxy/protocol/v1` and call
`v1.LoadExamples()`. Look up a filename such as `hello.json` in the returned
map. Each file contains one JSON message. Match WebSocket requests and
replies by envelope ID. Pairing uses HTTP, and the MCP examples use
`tools/call` over Streamable HTTP. Use `v1.ToolSchemas()` for `tools/list`.
