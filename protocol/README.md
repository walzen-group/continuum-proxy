# Continuum Proxy protocol

Import github.com/walzen-group/continuum-proxy/protocol from either peer.
The module uses the Go standard library. Both peers supply their own clock,
request IDs and transport.

## Pairing

The proxy posts PairStartRequest to /api/v1/proxies/pair/start. Use browser
for a browser link, headless for a terminal or env for Docker first boot.
PairStartResponse includes the code, its expiry and an optional browser URL.
A proxy with a provisioned code can skip the start request.

To complete pairing, post PairCompleteRequest to
/api/v1/proxies/pair/complete with the code and a PEM certificate request
in csr. Keep the private key on the proxy. PairCompleteResponse supplies
the machine ID, client certificate, CA certificate and daemon URL. Validate
checks required fields. The peers verify signatures and certificates.

## Messages and replies

Each WebSocket message contains one JSON object. For example, a proxy with
one active session sends this heartbeat:

```json
{
  "id": "p-17",
  "type": "heartbeat",
  "machine_id": "desk",
  "sent_at": "2026-12-26T10:15:00Z",
  "payload": {"active_sessions": 1}
}
```

Encode builds the envelope from the payload type. Decode returns the envelope,
a pointer to the concrete payload and an error. Check the error first. If the
payload fails validation, Decode still returns the envelope so the receiver
can reply with an error code and message. Compare machine_id with the paired
identity at the transport boundary.

Use Envelope.Reply to copy the request ID and machine ID into a reply with a
fresh timestamp. Choose distinct IDs for concurrent requests in both directions.
Match session_result by ID and check SessionResult.RequestType against the
pending request. Set exactly one result field. For an empty transcript or model
list, send an empty slice, since nil means the field is absent.

| Request | Successful reply |
| --- | --- |
| hello | hello_ack |
| heartbeat, session_send, session_stop | ack |
| session_launch | session_result with handle |
| session_compact | session_result with compact |
| session_activity | session_result with activity |
| session_transcript | session_result with transcript |
| session_usage | session_result with usage |
| models_list | session_result with models |
| usage_entry, meter_snapshot | ack after ingestion or deduplication |
| control with probe_request | control with probe_report |
| http_request | http_response |

The proxy sends session_event separately from command replies. For an
interactive terminal, it sends interactive_register with a string session ID.
Main replies with session_launch in interactive mode for the same session.
The proxy sends interactive_unregister when the terminal closes. Autonomous
launches start at Main. Session usage queries identify the harness and
subscription, even outside an active session.

For offline telemetry, preserve machine_id, idempotency_key and the original
recorded_at or captured_at when retrying. An envelope ID identifies an
exchange. The idempotency key identifies a sample across exchanges.

## HTTP streams

Use target api for /api/v1/ paths, exchanger for the git token exchanger,
or module with the advertised module name for a local service. Send the
escaped path and the raw query separately, omitting the leading question
mark. Headers map each name to an array of values. Go encodes body bytes
as base64, including binary image and git data.

A request or response with `more = true` starts a stream. Its sender follows
with http_chunk messages in order on the same envelope ID. Append each body
as it comes in, flushing SSE data immediately. A final chunk has
`more = false` and may be empty. Without more, the initial message is complete.
