package protocol_test

import (
	"testing"
	"time"

	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestHeartbeat_MatchedReplies(t *testing.T) {
	request := roundTrip(t, "heartbeat", protocol.Heartbeat{ActiveSessions: 2})
	failure := protocol.Error{Code: "offline", Message: "machine unavailable"}
	for _, p := range []protocol.Payload{protocol.Ack{}, failure} {
		reply, err := request.Reply(now.Add(time.Second), p)
		if err != nil || reply.ID != request.ID || reply.MachineID != request.MachineID || !reply.SentAt.After(request.SentAt) {
			t.Fatalf("reply: %+v, %v", reply, err)
		}
	}
	roundTrip(t, "ack", protocol.Ack{})
	roundTrip(t, "error", failure)
	if failure.Error() != "offline: machine unavailable" {
		t.Fatal(failure)
	}
}

func TestHeartbeat_InvalidFields(t *testing.T) {
	reject(t, protocol.Heartbeat{ActiveSessions: -1}, protocol.Error{Code: "busy"}, protocol.Error{Message: "bad"})
}
