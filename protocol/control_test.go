package protocol_test

import (
	"testing"

	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestControl_ProbeUpdate(t *testing.T) {
	roundTrip(t, "control", protocol.Control{Kind: protocol.ControlProbeRequest})
	roundTrip(t, "control", protocol.Control{Kind: protocol.ControlProbeReport, Report: &protocol.ProbeReport{
		Version: "dev", Commit: "abc", Checks: map[string]bool{"pi": true, "module": false}, Error: "module failed", RolledBack: true,
	}})
	roundTrip(t, "control", protocol.Control{Kind: protocol.ControlUpdateAvailable, Update: &protocol.UpdateAvailable{
		Version: "new", Commit: "def", ReleaseURL: "/releases/new",
	}})
}

func TestControl_InvalidBody(t *testing.T) {
	reject(t, protocol.Control{Kind: "unsupported"}, protocol.Control{Kind: protocol.ControlProbeReport},
		protocol.Control{Kind: protocol.ControlProbeRequest, Report: &protocol.ProbeReport{Version: "dev"}},
		protocol.Control{Kind: protocol.ControlUpdateAvailable, Update: &protocol.UpdateAvailable{}},
		protocol.Control{Kind: protocol.ControlUpdateAvailable, Update: &protocol.UpdateAvailable{Version: "new"}, Report: &protocol.ProbeReport{Version: "dev"}})
}
