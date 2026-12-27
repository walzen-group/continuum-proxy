package protocol_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/walzen-group/continuum-proxy/protocol"
)

var now = time.Date(2026, 12, 26, 10, 15, 0, 123000000, time.UTC)

func roundTrip(t *testing.T, typ string, p protocol.Payload) protocol.Envelope {
	t.Helper()
	wire, err := protocol.Encode("req-7", "host", now, p)
	if err != nil {
		t.Fatal(err)
	}
	e, got, err := protocol.Decode(wire)
	if err != nil {
		t.Fatal(err)
	}
	if e.ID != "req-7" || e.MachineID != "host" || e.SentAt != now || string(e.Type) != typ || e.Type != got.FrameType() {
		t.Fatalf("wrong envelope: %s", wire)
	}
	if !reflect.DeepEqual(reflect.ValueOf(got).Elem().Interface(), p) {
		t.Fatalf("decoded %#v, want %#v", got, p)
	}
	return e
}

func reject(t *testing.T, payloads ...protocol.Payload) {
	t.Helper()
	for _, p := range payloads {
		if _, err := protocol.Encode("req-7", "host", now, p); err == nil {
			t.Errorf("encoded invalid %#v", p)
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		e := protocol.Envelope{ID: "req-7", MachineID: "host", SentAt: now, Type: p.FrameType(), Payload: raw}
		if err := e.Validate(); err == nil {
			t.Errorf("accepted invalid %#v", p)
		}
	}
}

func TestEnvelope_WireFormat(t *testing.T) {
	wire, err := protocol.Encode("req-7", "host", now, &protocol.SessionSend{
		SessionID: "worker-1", Message: "go", Options: protocol.SendOptions{Policy: protocol.QueuedPolicyQueue},
	})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"id":"req-7","type":"session_send","machine_id":"host","sent_at":"2026-12-26T10:15:00.123Z","payload":{"session_id":"worker-1","message":"go","options":{"policy":"queue"}}}`
	if string(wire) != want {
		t.Fatalf("wire: %s", wire)
	}
	e, _, err := protocol.Decode(wire)
	if err != nil || e.Validate() != nil || !e.Type.Valid() {
		t.Fatalf("invalid frame: %v, %v", err, e.Validate())
	}
	if string(e.Payload) != `{"session_id":"worker-1","message":"go","options":{"policy":"queue"}}` {
		t.Fatalf("payload: %s", e.Payload)
	}
}

func TestEnvelope_BadHeader(t *testing.T) {
	for _, e := range []protocol.Envelope{
		{ID: " ", Type: protocol.TypeAck, MachineID: "host", SentAt: now},
		{ID: "ok", Type: protocol.TypeAck, SentAt: now},
		{ID: "ok", Type: protocol.TypeAck, MachineID: "host"},
	} {
		if _, err := protocol.NewEnvelope(e.ID, e.MachineID, e.SentAt, protocol.Ack{}); err == nil {
			t.Errorf("accepted header: %+v", e)
		}
		e.Payload = json.RawMessage(`{}`)
		if e.Validate() == nil {
			t.Errorf("validated header: %+v", e)
		}
	}
	if protocol.FrameType("ACK").Valid() {
		t.Fatal("accepted unknown type")
	}
	for _, p := range []protocol.Payload{nil, (*protocol.Ack)(nil)} {
		if _, err := protocol.NewEnvelope("id", "host", now, p); err == nil {
			t.Error("accepted nil payload")
		}
	}
}

func TestDecode_ErrorReply(t *testing.T) {
	data := []byte(`{"id":"1","machine_id":"host","sent_at":"2026-12-26T12:00:00Z","type":"session_launch","payload":{}}`)
	e, p, err := protocol.Decode(data)
	if err == nil || p != nil || e.ID != "1" {
		t.Fatalf("unexpected decode: %+v, %+v, %v", e, p, err)
	}
	reply, err := e.Reply(now, protocol.Error{Code: "invalid", Message: err.Error()})
	if err != nil || reply.Type != protocol.TypeError || reply.ID != "1" {
		t.Fatalf("error reply: %+v, %v", reply, err)
	}
}

func TestDecode_BadFrames(t *testing.T) {
	const prefix = `{"id":"1","machine_id":"host","sent_at":"2026-12-26T12:00:00Z",`
	for _, suffix := range []string{
		``, `"type":"ack"}`, `"type":"hello","payload":{}}`, `"type":"bogus","payload":{}}`,
		`"type":"ack","payload":null}`, `"type":"ack","payload":[]}`, `"type":"ack","payload":{}}{}`,
		`"type":"ack","payload":{},"version":1}`, `"type":"ack","payload":{"code":"x"}}`,
		`"type":"session_stop","payload":{"session_id":123}}`,
	} {
		if _, _, err := protocol.Decode([]byte(prefix + suffix)); err == nil {
			t.Errorf("accepted %s", suffix)
		}
	}
}
