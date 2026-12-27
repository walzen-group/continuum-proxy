package protocol_test

import (
	"strings"
	"testing"

	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestSession_Commands(t *testing.T) {
	roundTrip(t, "session_send", protocol.SessionSend{SessionID: "s", Message: "hello"})
	roundTrip(t, "session_compact", protocol.SessionCompact{SessionID: "s"})
	roundTrip(t, "session_stop", protocol.SessionStop{SessionID: "s", Force: true, Reason: "cancel"})
	roundTrip(t, "session_activity", protocol.SessionActivity{SessionID: "s"})
	roundTrip(t, "session_transcript", protocol.SessionTranscript{SessionID: "s", Limit: 20})
	roundTrip(t, "session_usage", protocol.SessionUsage{Harness: "pi", SubscriptionID: "sub"})
	roundTrip(t, "models_list", protocol.ModelsList{Harness: "pi"})
}

func TestSession_RichSend(t *testing.T) {
	for _, policy := range []protocol.QueuedMessagePolicy{protocol.QueuedPolicyQueue, protocol.QueuedPolicySteer, protocol.QueuedPolicyInterrupt} {
		e := roundTrip(t, "session_send", protocol.SessionSend{SessionID: "s", Options: protocol.SendOptions{
			Images: []protocol.PromptImage{{Data: "AQI=", MimeType: "image/png"}}, Policy: policy,
		}})
		if !strings.Contains(string(e.Payload), `"mimeType":"image/png"`) {
			t.Errorf("image: %s", e.Payload)
		}
	}
}

func TestSession_InvalidCommands(t *testing.T) {
	reject(t, protocol.SessionSend{Message: "hi"}, protocol.SessionSend{SessionID: "s"},
		protocol.SessionSend{SessionID: "s", Message: "hi", Options: protocol.SendOptions{Policy: "now"}},
		protocol.SessionSend{SessionID: "s", Options: protocol.SendOptions{Images: []protocol.PromptImage{{Data: "AQI="}}}},
		protocol.SessionCompact{}, protocol.SessionStop{}, protocol.SessionActivity{}, protocol.SessionTranscript{SessionID: "s", Limit: -1},
		protocol.SessionUsage{Harness: "pi"}, protocol.ModelsList{})
}
