package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type FrameType string

const (
	TypeHello             FrameType = "hello"
	TypeHelloAck          FrameType = "hello_ack"
	TypeHeartbeat         FrameType = "heartbeat"
	TypeAck               FrameType = "ack"
	TypeError             FrameType = "error"
	TypeSessionLaunch     FrameType = "session_launch"
	TypeSessionSend       FrameType = "session_send"
	TypeSessionCompact    FrameType = "session_compact"
	TypeSessionStop       FrameType = "session_stop"
	TypeSessionActivity   FrameType = "session_activity"
	TypeSessionTranscript FrameType = "session_transcript"
	TypeSessionUsage      FrameType = "session_usage"
	TypeModelsList        FrameType = "models_list"
	TypeSessionResult     FrameType = "session_result"
	TypeSessionEvent      FrameType = "session_event"
	TypeHTTPRequest       FrameType = "http_request"
	TypeHTTPResponse      FrameType = "http_response"
	TypeHTTPChunk         FrameType = "http_chunk"
	TypeUsageEntry        FrameType = "usage_entry"
	TypeMeterSnapshot     FrameType = "meter_snapshot"
	TypeControl           FrameType = "control"
)

type Envelope struct {
	ID        string          `json:"id"`
	Type      FrameType       `json:"type"`
	MachineID string          `json:"machine_id"`
	SentAt    time.Time       `json:"sent_at"`
	Payload   json.RawMessage `json:"payload"`
}

type Payload interface {
	FrameType() FrameType
	validate(machineID string) error
}

var newPayload = map[FrameType]func() Payload{
	TypeHello:             func() Payload { return new(Hello) },
	TypeHelloAck:          func() Payload { return new(HelloAck) },
	TypeHeartbeat:         func() Payload { return new(Heartbeat) },
	TypeAck:               func() Payload { return new(Ack) },
	TypeError:             func() Payload { return new(Error) },
	TypeSessionLaunch:     func() Payload { return new(SessionLaunch) },
	TypeSessionSend:       func() Payload { return new(SessionSend) },
	TypeSessionCompact:    func() Payload { return new(SessionCompact) },
	TypeSessionStop:       func() Payload { return new(SessionStop) },
	TypeSessionActivity:   func() Payload { return new(SessionActivity) },
	TypeSessionTranscript: func() Payload { return new(SessionTranscript) },
	TypeSessionUsage:      func() Payload { return new(SessionUsage) },
	TypeModelsList:        func() Payload { return new(ModelsList) },
	TypeSessionResult:     func() Payload { return new(SessionResult) },
	TypeSessionEvent:      func() Payload { return new(SessionEvent) },
	TypeHTTPRequest:       func() Payload { return new(HTTPRequest) },
	TypeHTTPResponse:      func() Payload { return new(HTTPResponse) },
	TypeHTTPChunk:         func() Payload { return new(HTTPChunk) },
	TypeUsageEntry:        func() Payload { return new(UsageEntry) },
	TypeMeterSnapshot:     func() Payload { return new(MeterSnapshot) },
	TypeControl:           func() Payload { return new(Control) },
}

func (t FrameType) Valid() bool {
	return newPayload[t] != nil
}

func NewEnvelope(id, machineID string, sentAt time.Time, p Payload) (Envelope, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return Envelope{}, err
	}
	if bytes.Equal(raw, []byte("null")) {
		return Envelope{}, errors.New("missing payload")
	}
	e := Envelope{ID: id, Type: p.FrameType(), MachineID: machineID, SentAt: sentAt, Payload: raw}
	if err := e.validateHeader(); err != nil {
		return Envelope{}, err
	}
	if err := p.validate(machineID); err != nil {
		return Envelope{}, fmt.Errorf("%s: %w", e.Type, err)
	}
	return e, nil
}

func (e Envelope) Reply(sentAt time.Time, p Payload) (Envelope, error) {
	reply, err := NewEnvelope(e.ID, e.MachineID, sentAt, p)
	if err != nil {
		return Envelope{}, err
	}
	if result, ok := p.(interface{ RequestType() FrameType }); ok && result.RequestType() != e.Type {
		return Envelope{}, fmt.Errorf("unexpected session result for %s", e.Type)
	}
	return reply, nil
}

func Encode(id, machineID string, sentAt time.Time, p Payload) ([]byte, error) {
	e, err := NewEnvelope(id, machineID, sentAt, p)
	if err != nil {
		return nil, err
	}
	return json.Marshal(e)
}

func Decode(data []byte) (Envelope, Payload, error) {
	var e Envelope
	if err := decodeObject(data, &e); err != nil {
		return Envelope{}, nil, fmt.Errorf("envelope: %w", err)
	}
	p, err := e.DecodePayload()
	return e, p, err
}

func (e Envelope) Validate() error {
	_, err := e.DecodePayload()
	return err
}

func (e Envelope) validateHeader() error {
	if blank(e.ID) || blank(e.MachineID) || e.SentAt.IsZero() {
		return errors.New("id, machine_id and sent_at are required")
	}
	if !e.Type.Valid() {
		return fmt.Errorf("unknown frame type %q", e.Type)
	}
	return nil
}

func (e Envelope) DecodePayload() (Payload, error) {
	if err := e.validateHeader(); err != nil {
		return nil, err
	}
	p := newPayload[e.Type]()
	if err := decodeObject(e.Payload, p); err != nil {
		return nil, fmt.Errorf("%s: %w", e.Type, err)
	}
	if err := p.validate(e.MachineID); err != nil {
		return nil, fmt.Errorf("%s: %w", e.Type, err)
	}
	return p, nil
}

func decodeObject(data []byte, dest any) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return errors.New("expected JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dest); err != nil {
		return err
	}
	if dec.InputOffset() != int64(len(data)) {
		return errors.New("trailing data")
	}
	return nil
}

func blank(s string) bool {
	return strings.TrimSpace(s) == ""
}
