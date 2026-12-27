package v1

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func examples(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	data, err := LoadExamples()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Check the decoded value too: re-encoding a RawMessage alone hides field loss.
func roundTrip(t *testing.T, data json.RawMessage, dst any) {
	t.Helper()
	if err := json.Unmarshal(data, dst); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(dst)
	if err != nil {
		t.Fatal(err)
	}
	decode := func(raw []byte) any {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if !reflect.DeepEqual(decode(data), decode(encoded)) {
		t.Fatalf("changed on round trip:\n%s\n=> %s", data, encoded)
	}
}

// Both peers must preserve the correlation ID and distinguish versions.
func TestEnvelopeRoundTrip(t *testing.T) {
	var env Envelope
	roundTrip(t, examples(t)["hello.json"], &env)
	if env.ID != "hello-1" || env.Version != Version || Version != "v1" || env.Kind != KindHello {
		t.Fatalf("unexpected hello: %+v", env)
	}
	var hello Hello
	roundTrip(t, env.Payload, &hello)
	if hello.MachineID != "birch" || !hello.Logins[0].SignedIn || hello.AppliedRevision != 7 {
		t.Fatalf("incomplete hello: %+v", hello)
	}
}

var control = map[MessageKind]func() any{
	KindHello:                   payload[Hello],
	KindHelloAck:                payload[HelloAck],
	KindHarnessRequest:          payload[HarnessRequest],
	KindHarnessResponse:         payload[HarnessResponse],
	KindCLIForwardRequest:       payload[CLIForwardRequest],
	KindCLIForwardResponse:      payload[CLIForwardResponse],
	KindRoomSnapshot:            payload[RoomSnapshot],
	KindRoomDetachRequest:       payload[RoomDetachRequest],
	KindRoomReadRequest:         payload[RoomReadRequest],
	KindRoomReadResponse:        payload[RoomReadResponse],
	KindAttachmentTransfer:      payload[AttachmentTransfer],
	KindTranscriptRequest:       payload[TranscriptRequest],
	KindTranscriptResponse:      payload[TranscriptResponse],
	KindReviewProbeRequest:      payload[ReviewProbeRequest],
	KindReviewProbeResponse:     payload[ReviewProbeResponse],
	KindCheckPathRequest:        payload[CheckPathRequest],
	KindCheckPathResponse:       payload[CheckPathResponse],
	KindHandoffSnapshotRequest:  payload[HandoffSnapshotRequest],
	KindHandoffSnapshotResponse: payload[HandoffSnapshotResponse],
	KindHandoffStageRequest:     payload[HandoffStageRequest],
	KindHandoffVerifyResponse:   payload[HandoffVerifyResponse],
	KindUpdateCommand:           payload[UpdateCommand],
	KindProbeReport:             payload[ProbeReport],
}

func payload[T any]() any { return new(T) }

var pairing = map[string]func() any{
	"start_pairing_request.json":     payload[StartPairingRequest],
	"start_pairing_response.json":    payload[StartPairingResponse],
	"complete_pairing_request.json":  payload[CompletePairingRequest],
	"complete_pairing_response.json": payload[CompletePairingResponse],
}

type toolTypes struct{ params, result func() any }

var tools = map[string]toolTypes{
	"request_work":     {payload[RequestWorkParams], payload[RequestWorkResult]},
	"check_assignment": {payload[CheckAssignmentParams], payload[CheckAssignmentResult]},
	"report_result":    {payload[ReportResultParams], payload[ReportResultResult]},
}

// Each public example must decode into its concrete type without losing fields.
func TestExamplesValid(t *testing.T) {
	files := examples(t)
	seen := make(map[MessageKind]bool)
	calls := make(map[string]bool)
	for name, data := range files {
		t.Run(name, func(t *testing.T) {
			if newPair, ok := pairing[name]; ok {
				roundTrip(t, data, newPair())
				return
			}
			for tool, types := range tools {
				switch name {
				case tool + "_request.json":
					var req JSONRPCRequest
					roundTrip(t, data, &req)
					var call CallToolParams
					roundTrip(t, req.Params, &call)
					if req.JSONRPC != "2.0" || req.Method != "tools/call" || call.Name != tool || len(req.ID) == 0 {
						t.Fatal("invalid tool call")
					}
					roundTrip(t, call.Arguments, types.params())
					return
				case tool + "_response.json":
					var resp JSONRPCResponse
					roundTrip(t, data, &resp)
					var result CallToolResult
					roundTrip(t, resp.Result, &result)
					var req JSONRPCRequest
					roundTrip(t, files[tool+"_request.json"], &req)
					if resp.JSONRPC != "2.0" || !bytes.Equal(resp.ID, req.ID) || resp.Error != nil || result.IsError {
						t.Fatal("unexpected tool response")
					}
					roundTrip(t, result.StructuredContent, types.result())
					return
				}
			}
			var env Envelope
			roundTrip(t, data, &env)
			newPayload, ok := control[env.Kind]
			if !ok || env.ID == "" || env.Version != Version {
				t.Fatalf("invalid envelope: %+v", env)
			}
			p := newPayload()
			roundTrip(t, env.Payload, p)
			seen[env.Kind] = true
			if r, ok := p.(*HarnessRequest); ok {
				calls[r.Method] = true
			}
		})
	}
	for k := range control {
		if !seen[k] {
			t.Errorf("missing %s", k)
		}
	}
	for _, m := range []string{"start", "prompt", "compact", "close", "list", "stopped", "kept_folders", "archive_workspaces", "import", "daemon_version"} {
		if !calls[m] {
			t.Errorf("missing harness method %s", m)
		}
	}
}

func validate(t *testing.T, schema *jsonschema.Schema, data json.RawMessage) error {
	t.Helper()
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	return resolved.Validate(value)
}

// A client must be able to send the examples using tools/list, including the
// assignment version. Reject missing identity and unknown decisions/outcomes.
func TestMCPToolSchemas(t *testing.T) {
	files := examples(t)
	listed := ToolSchemas()
	if len(listed) != len(tools) {
		t.Fatalf("got %d tools", len(listed))
	}
	seen := map[string]bool{}
	for _, tool := range listed {
		if _, ok := tools[tool.Name]; !ok || seen[tool.Name] {
			t.Fatalf("unexpected tool %s", tool.Name)
		}
		seen[tool.Name] = true
		var req JSONRPCRequest
		roundTrip(t, files[tool.Name+"_request.json"], &req)
		var call CallToolParams
		roundTrip(t, req.Params, &call)
		var resp JSONRPCResponse
		roundTrip(t, files[tool.Name+"_response.json"], &resp)
		var result CallToolResult
		roundTrip(t, resp.Result, &result)
		if err := validate(t, tool.InputSchema, call.Arguments); err != nil {
			t.Fatal(err)
		}
		if err := validate(t, tool.OutputSchema, result.StructuredContent); err != nil {
			t.Fatal(err)
		}
		if validate(t, tool.InputSchema, []byte("{}")) == nil {
			t.Errorf("%s accepted empty input", tool.Name)
		}
		switch tool.Name {
		case "check_assignment":
			if validate(t, tool.OutputSchema, bytes.Replace(result.StructuredContent, []byte("confirm"), []byte("other"), 1)) == nil {
				t.Error("accepted unknown decision")
			}
		case "report_result":
			if validate(t, tool.InputSchema, bytes.Replace(call.Arguments, []byte("done"), []byte("other"), 1)) == nil {
				t.Error("accepted unknown outcome")
			}
		}
	}
}

// Main must name the affected role and the machine that needs a login.
func TestMissingLoginIssueFormat(t *testing.T) {
	issue := MissingLoginIssue{Machine: "Birch", Role: "atlas-coder", Project: "Atlas"}
	if got := issue.String(); got != "Birch cannot run atlas-coder for Atlas. Sign in to the required subscription on Birch." {
		t.Fatal(got)
	}
}

// The headless client submits the same code with its CSR and gets public certificates.
func TestPairingPayloads(t *testing.T) {
	files := examples(t)
	var start StartPairingRequest
	var code StartPairingResponse
	var complete CompletePairingRequest
	var cert CompletePairingResponse
	roundTrip(t, files["start_pairing_request.json"], &start)
	roundTrip(t, files["start_pairing_response.json"], &code)
	roundTrip(t, files["complete_pairing_request.json"], &complete)
	roundTrip(t, files["complete_pairing_response.json"], &cert)
	if start.MachineName == "" || code.BrowserURL == "" || code.ExpiresAt.IsZero() || complete.Code == "" || complete.Code != code.Code || complete.CSR == "" || cert.MachineID == "" || cert.ClientCertPEM == "" || cert.CACertPEM == "" || cert.DaemonURL == "" {
		t.Fatal("incomplete pairing exchange")
	}
}
