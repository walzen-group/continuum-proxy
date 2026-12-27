package protocol_test

import (
	"testing"

	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestResult_RequestTypes(t *testing.T) {
	for typ, r := range map[protocol.FrameType]protocol.SessionResult{
		protocol.TypeSessionLaunch: {Handle: &protocol.SessionHandle{
			SessionID: "s", Harness: "pi", SupervisorID: "runner", StartedAt: now,
			RenderedHooks:      []protocol.RenderedHook{{Name: "log", Status: "native"}},
			RenderedExtensions: []protocol.RenderedExtension{{Name: "tools", Resolution: "cli"}},
		}},
		protocol.TypeSessionCompact: {Compact: &protocol.CompactResult{
			SessionID: "s", NewSessionID: "s2", BeforeTokens: 150, AfterTokens: 3, CompactedAt: now,
		}},
		protocol.TypeSessionActivity: {Activity: &protocol.ActivityReport{
			SessionID: "s", State: protocol.StateWarm, LastEventAt: now, LastTool: "read", CurrentTurn: 2, ContextTokens: 64,
		}},
		protocol.TypeSessionTranscript: {Transcript: []protocol.TranscriptMessage{{Role: "user", Content: "go", Timestamp: now}}},
		protocol.TypeSessionUsage: {Usage: &protocol.UsageReport{
			Harness: "pi", SubscriptionID: "sub", CollectedAt: now, AllowPooling: true,
			Windows: []protocol.UsageWindow{{Name: "weekly", Used: 8, Limit: 10, Percent: 80, ResetsAt: now}},
			Weights: protocol.TokenWeights{Input: 1, Output: 2, CacheRead: 0.1, CacheWrite: 0.7},
		}},
		protocol.TypeModelsList: {Models: []protocol.ModelInfo{{ID: "m"}}},
	} {
		e := roundTrip(t, "session_result", r)
		p, err := e.DecodePayload()
		if err != nil || p.(*protocol.SessionResult).RequestType() != typ {
			t.Errorf("wrong result for %s: %+v, %v", typ, p, err)
		}
	}
}

func TestResult_MatchedReply(t *testing.T) {
	request := roundTrip(t, "models_list", protocol.ModelsList{Harness: "pi"})
	models := protocol.SessionResult{Models: []protocol.ModelInfo{}}
	for _, p := range []protocol.Payload{models, &models} {
		reply, err := request.Reply(now, p)
		if err != nil || reply.ID != request.ID || reply.Type != protocol.TypeSessionResult {
			t.Fatalf("reply: %+v, %v", reply, err)
		}
	}
	if _, err := request.Reply(now, protocol.SessionResult{Transcript: []protocol.TranscriptMessage{}}); err == nil {
		t.Fatal("accepted transcript for models_list")
	}
}

func TestResult_EmptyLists(t *testing.T) {
	roundTrip(t, "session_result", protocol.SessionResult{Models: []protocol.ModelInfo{}})
	roundTrip(t, "session_result", protocol.SessionResult{Transcript: []protocol.TranscriptMessage{}})
}

func TestResult_InvalidVariants(t *testing.T) {
	reject(t, protocol.SessionResult{}, protocol.SessionResult{Models: []protocol.ModelInfo{}, Transcript: []protocol.TranscriptMessage{}},
		protocol.SessionResult{Activity: &protocol.ActivityReport{SessionID: "s", State: "other"}},
		protocol.SessionResult{Handle: &protocol.SessionHandle{SessionID: "s"}},
		protocol.SessionResult{Compact: &protocol.CompactResult{}}, protocol.SessionResult{Usage: &protocol.UsageReport{}})
}
