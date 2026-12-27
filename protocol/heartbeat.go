package protocol

import "errors"

type Heartbeat struct {
	ActiveSessions int `json:"active_sessions"`
}

type Ack struct{}

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (Heartbeat) FrameType() FrameType { return TypeHeartbeat }
func (Ack) FrameType() FrameType       { return TypeAck }
func (Error) FrameType() FrameType     { return TypeError }

func (h Heartbeat) validate(string) error {
	if h.ActiveSessions < 0 {
		return errors.New("negative active_sessions")
	}
	return nil
}

func (Ack) validate(string) error { return nil }

func (e Error) validate(string) error {
	if blank(e.Code) || blank(e.Message) {
		return errors.New("code and message are required")
	}
	return nil
}

func (e Error) Error() string { return e.Code + ": " + e.Message }
