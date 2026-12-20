# Continuum proxy

A paired machine runs agents in its own checkouts. Main keeps the task queue,
room log and assignments. Pairing a machine does not grant project access.

The first release, v0.1.0, contains the [Go protocol package](protocol/v1)
and [example exchanges](protocol/v1/testdata). It does not include executables.

## Planned commands

| Command | Purpose |
| --- | --- |
| `continuum-proxy` | Pair the machine, run sessions and request work. |
| `continuum` | Forward a session's CLI requests to Main. |
| `continuum-sandbox` | Launch agents with local file access limits. |
| `continuum-proxy-supervisor` | Install updates and roll back failed probes. |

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
