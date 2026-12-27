package protocol_test

import (
	"testing"

	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestEvent_HubKinds(t *testing.T) {
	e := protocol.SessionEvent{
		SessionID: "s", Machine: "host", Harness: "pi", Project: "art", Room: "lobby", TaskID: "42", Model: "m", Role: "worker",
		Timestamp: now, Attributes: map[string]string{"turn": "3"},
	}
	for _, kind := range []protocol.EventKind{
		protocol.EventLaunched, protocol.EventTurnStarted, protocol.EventToolCall, protocol.EventCLIVerb, protocol.EventTurnFinished,
		protocol.EventSessionIdle, protocol.EventCompacting, protocol.EventSessionCompacted, protocol.EventSessionRotated,
		protocol.EventInteractiveRegister, protocol.EventInteractiveUnregister,
	} {
		e.Seq++
		e.Kind = kind
		roundTrip(t, "session_event", e)
	}
	e.Kind = protocol.EventUsageSample
	e.Usage = &protocol.UsageSample{SessionID: "s", Harness: "pi", InputTokens: 10, OutputTokens: 3, CacheReadTokens: 4, Timestamp: now}
	roundTrip(t, "session_event", e)
}

func TestEvent_ExitReasons(t *testing.T) {
	for _, reason := range []protocol.ExitReason{
		protocol.ExitClean, protocol.ExitTransientError, protocol.ExitQuotaExhausted, protocol.ExitSafetyClassifier, protocol.ExitFatal,
	} {
		roundTrip(t, "session_event", protocol.SessionEvent{
			SessionID: "s", Harness: "pi", Kind: protocol.EventExited, Timestamp: now, ExitReason: reason, ExitDetail: "done",
		})
	}
}

func TestEvent_InvalidSamples(t *testing.T) {
	e := protocol.SessionEvent{SessionID: "s", Harness: "pi", Timestamp: now, Kind: "unknown"}
	reject(t, e)
	e.Kind = protocol.EventExited
	reject(t, e)
	e.ExitReason = "unknown"
	reject(t, e)
	e.Kind, e.ExitReason = protocol.EventUsageSample, ""
	reject(t, e)
	e.Usage = &protocol.UsageSample{SessionID: "other", Harness: "pi"}
	reject(t, e)
	e.Usage = &protocol.UsageSample{SessionID: "s", Harness: "pi", InputTokens: -1}
	reject(t, e)
}
