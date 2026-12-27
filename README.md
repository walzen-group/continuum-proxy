# Continuum Proxy

Run Continuum sessions on a paired machine. Main owns assignments, permissions
and budgets. This client runs local Paseo agents or an interactive terminal,
forwards the standard Continuum CLI's HTTP requests, and delivers usage records.
The [wire contract](protocol/README.md) is a separate Go module.

## Pair a machine

Install the two executables from the same release. The proxy stores its
configuration and state in ~/.continuum-proxy by default. Set
CONTINUUM_PROXY_ROOT or pass --root after the command to choose another root.
Use a separate root and identity for each concurrently connected client.

```sh
continuum-proxy pair --url https://main.example.org --mode browser
continuum-proxy serve
```

Approve the URL shown in the terminal. For a headless machine use --mode
headless with CONTINUUM_PROXY_TOKEN for an authorized start, or set
CONTINUUM_PROXY_PAIR_CODE to redeem an existing code. Only a CSR leaves the
machine. Main returns the client certificate, CA and WSS endpoint. The proxy
checks the certificate chain and local key before switching state/pairing.json
to the new certificate directory. The four files use mode 0600 on Unix.

The client sends hello over TLS 1.3 with its client certificate. It waits for
acknowledgement before dispatching work, retries disconnected links with
exponential backoff up to one minute, and sends heartbeats at Main's interval.
The ordered queue in state/buffer holds each usage entry and meter snapshot
until Main acknowledges ingestion. A retry keeps the original idempotency key
and collection time. Lifecycle events do not submit a second usage charge.

## Configure local services

Put optional settings in proxy.toml under the root. The following paths and
account names are examples. Use absolute paths visible on this machine.

```toml
paseo = "/usr/local/bin/paseo"
runtime = ["/opt/continuum/bin"]

[accounts.work]
provider = "anthropic"
account_id = "seat-1"
account_label = "Work"
signed_in = true

[harnesses.claude-code]
path = "/usr/local/bin/claude"

[harnesses.pi]
url = "https://packages.example.org/pi-linux-amd64"
sha256 = "REPLACE_WITH_THE_PUBLISHER_SHA256"
models = [{ id = "example", display_name = "Example" }]

[[modules]]
name = "render"
service_url = "http://127.0.0.1:8188"
openapi_path = "/openapi.json"
auth_header = "X-Service-Key"
auth_key_file = "/etc/render/key"
```

Account table names are subscription IDs. Installed harness versions come
from --version; model discovery uses Paseo with the configured model list
as a fallback. The image bundles no harnesses. For agy, claude-code, pi and
vibe, use an installed executable on PATH, set path, or supply an executable
URL and SHA-256. The manager verifies the bytes and runs --version before
switching the bin link. A failed probe leaves the previous binary active.
Windows replaces the executable instead of requiring symlink privileges.

```sh
continuum-proxy harness install pi
```

Run this before starting the service to advertise a new managed harness on
its first connection. A launch also installs the requested pinned binary on
demand. For autonomous Vibe, Paseo needs vibe-acp. Set its path or URL and
SHA-256 separately under harnesses.vibe.acp. For interactive Vibe use vibe.

Main addresses modules by name. Register the corresponding proxy transport
and machine on Main. Set socket_path instead of service_url for a Unix service.
The proxy maps GET /openapi.json to openapi_path and reads any service key
locally. Requests and replies support binary bodies and streamed HTTP chunks.

## Sessions

Autonomous execution requires Paseo (CLI contract tested against 0.22.4),
Linux bubblewrap with user and PID namespaces, or macOS sandbox-exec.
Each launch starts a foreground Paseo daemon with its own socket and home.
The proxy waits for provider discovery, then runs the requested agent. Stop
cancels the sandbox and waits for exit. Linux mounts the project under
projects/NAME and a per-session state directory read/write, mounts runtime
paths read-only, and directs temporary files to TMPDIR under session state.
The /tmp mount is read-only. Keep local provider credentials available to the
session through Main's launch environment or the configured runtime paths.

Install the standard v3 continuum executable on PATH and make its directory
visible inside the sandbox. The client supplies CONTINUUM_URL and
CONTINUUM_API_URL for the API, CONTINUUM_EXCHANGER_URL for git, and the
session ID, secret and token. Both loopback listeners bind ephemeral ports.
They forward HTTP, not command-line arguments.

Interactive sessions use the caller's terminal and current directory on
Windows, macOS and Linux. Use -- to separate native flags. The default role
is project or room; use --role to select a project share's role.

```sh
continuum-proxy --interactive --harness pi --project research -- --verbose
continuum-proxy --interactive --harness claude-code --room studio
```

Main returns the instructions and skill paths at registration. Make skill
files available locally. The client reads new JSONL usage records, including
nested message usage. It selects a private session directory for pi, a new
session UUID for Claude Code, an agy log file, or the Vibe session log tree.
If the installed version writes usage elsewhere, set transcript under its
harness table to a local JSONL path or glob. The pattern supports environment
variables and a {session} placeholder. Only token and cost records in the
selected files can be reported. Close the harness to unregister.

## Docker and Unraid

Use ghcr.io/walzen-group/continuum-proxy:latest after release, or build
locally. Enable Autostart in Unraid. Map a persistent volume to
/var/lib/continuum-proxy, writable by the node user (UID 1000). Set
CONTINUUM_PROXY_URL, CONTINUUM_PROXY_NAME and CONTINUUM_PROXY_PAIR_CODE
for first boot. Remove the one-time code after pairing. No inbound port is
required. For autonomous work the container runtime must support nested
bubblewrap namespaces and mounts. Verify this on the host before routing work.

```sh
docker build -t continuum-proxy .
docker run -d --restart unless-stopped --name continuum-proxy \
  -v continuum-proxy:/var/lib/continuum-proxy \
  -e CONTINUUM_PROXY_URL -e CONTINUUM_PROXY_NAME -e CONTINUUM_PROXY_PAIR_CODE \
  continuum-proxy
```

Tini starts the supervisor. It restarts a crashed process after two seconds
and checks the root's update.json every minute. To approve an update, place
an object with version, release_url (a raw proxy executable) and sha256 in
that file. Main's offers are saved separately in state/update-available.json.
The supervisor probes the candidate against the local root before replacing
the current executable. Use `continuum-proxy probe` to check an installation.

## Build and check

```sh
go build -o bin/ ./cmd/...
go vet ./...
CGO_ENABLED=1 go test -race ./...
(cd protocol && go vet ./... && CGO_ENABLED=1 go test -race ./...)
nix build
```

CI builds both programs for Linux amd64/arm64, Darwin amd64/arm64 and Windows
amd64. Version tags publish raw binaries, SHA256SUMS and a multi-architecture
Linux image. On Unix, mark downloaded binaries executable before use.
