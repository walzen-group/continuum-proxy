# Continuum proxy

A paired machine runs agents in its own checkouts. Main keeps the task queue,
room log and assignments. Pairing a machine does not grant project access.

The [Continuum v3 protocol](protocol) is a standalone Go module. The
current binaries still use the [legacy package](legacy/v1) and its
[example exchanges](legacy/v1/testdata).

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

## Start the Docker image

1. Load the Linux amd64 image from the release.

   ```sh
   docker load -i continuum-proxy-image-linux-amd64.tar.gz
   ```

   Expect the tag to be proxy: followed by the full release commit.

2. Mount a named volume at /var/lib/continuum-proxy. Use a container policy
   that permits bubblewrap to create namespaces and mounts as UID 1000.
   See [the Ubuntu runner policy](image/namespace-policy.sh) and
   [the launch flags](.github/workflows/ci.yml) for the CI example.

   The supervisor checks the sandbox before it waits for pairing. If Docker
   blocks the check, the supervisor exits.

## Install and update harnesses

The image and Linux profile include the tools for running agents. Neither
includes a harness. On first use the proxy downloads the selected client
from its publisher. Later launches reuse that copy, even after a container
restart with the same volume.

1. Check which clients you have. On native Linux, set CONTINUUM_ROOT to
   the directory you chose during setup. Docker already sets it.

   ```sh
   continuum-proxy harness list
   ```

   On a new volume expect "not installed" for claude, agy, pi and vibe.

2. To prepare for offline use, install a client while connected.

   ```sh
   continuum-proxy harness install pi
   ```

   Expect the version and the path to the launcher under harnesses/bin.
   Use all as the name to install every client.

3. Check for updates to installed clients.

   ```sh
   continuum-proxy harness update
   ```

   Each result says whether the version changed. If a download or version
   check fails, the previous version stays active. To select a particular
   version, put --version and the version number before the client name.

### Automatic checks

The daemon checks installed clients every 24 hours by default. To change
the interval and pin a client, edit proxy.toml and restart the daemon.

```toml
[harnesses]
auto_update = true
check_interval_hours = 12

[harnesses.versions]
pi = "1.10.0"
```

Set auto_update to false to disable the timer. An explicit --version
overrides the pin for that command. The next scheduled check uses the pin.

### Download sources

Claude Code comes from the Claude release manifest, agy and Vibe from
their GitHub releases, and pi from npm. The proxy verifies the Claude
checksum and the GitHub asset digests when available. npm checks package
integrity and runs with install scripts disabled. The proxy runs each
candidate with --version in a temporary home before switching the current
link. Keep the harnesses directory on the local volume. Do not publish it.

## Check the protocol locally

Use Go 1.24 or later. From the repository root, run:

```sh
cd protocol
go vet ./...
CGO_ENABLED=1 go test -race ./...
```

The v3 tests run offline with the Go standard library. Run `go test ./...`
from the repository root to test the existing binaries and legacy package.

## Use the legacy examples

Import github.com/walzen-group/continuum-proxy/legacy/v1 and call
v1.LoadExamples(). Look up a filename such as hello.json in the returned
map. Each file contains one JSON message. Match WebSocket requests and
replies by envelope ID. Pairing uses HTTP, and the MCP examples use
tools/call over Streamable HTTP. Use v1.ToolSchemas() for tools/list.
