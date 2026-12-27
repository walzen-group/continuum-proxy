package protocol_test

import (
	"encoding/json"
	"testing"

	"github.com/walzen-group/continuum-proxy/protocol"
)

func pairRoundTrip[T interface {
	comparable
	Validate() error
}](t *testing.T, want T, wire string) {
	t.Helper()
	data, err := json.Marshal(want)
	if err != nil || string(data) != wire {
		t.Fatalf("wire: %s, %v", data, err)
	}
	var got T
	if err := json.Unmarshal(data, &got); err != nil || got != want || got.Validate() != nil {
		t.Fatalf("decoded: %+v, %v, %v", got, err, got.Validate())
	}
}

func TestPairing_StartModes(t *testing.T) {
	for _, mode := range []protocol.PairMode{protocol.PairBrowser, protocol.PairHeadless, protocol.PairEnv} {
		pairRoundTrip(t, protocol.PairStartRequest{Mode: mode, MachineName: "desk"}, `{"mode":"`+string(mode)+`","machine_name":"desk"}`)
	}
	pairRoundTrip(t, protocol.PairStartResponse{Code: "A1", BrowserURL: "/pair", ExpiresAt: now},
		`{"code":"A1","browser_url":"/pair","expires_at":"2026-12-26T10:15:00.123Z"}`)
}

func TestPairing_PublicMaterial(t *testing.T) {
	pairRoundTrip(t, protocol.PairCompleteRequest{Code: "A1", CSR: "request\n"}, `{"code":"A1","csr":"request\n"}`)
	pairRoundTrip(t, protocol.PairCompleteResponse{MachineID: "host", ClientCertPEM: "cert\n", CACertPEM: "ca\n", DaemonURL: "/ws"},
		`{"machine_id":"host","client_cert_pem":"cert\n","ca_cert_pem":"ca\n","daemon_url":"/ws"}`)
}

func TestPairing_MissingFields(t *testing.T) {
	for _, v := range []interface{ Validate() error }{
		protocol.PairStartRequest{MachineName: "desk", Mode: "other"}, protocol.PairStartRequest{Mode: protocol.PairEnv},
		protocol.PairStartResponse{Code: "A1"}, protocol.PairCompleteRequest{Code: "A1"}, protocol.PairCompleteRequest{CSR: "request"},
		protocol.PairCompleteResponse{MachineID: "host", ClientCertPEM: "cert", DaemonURL: "/ws"},
	} {
		if v.Validate() == nil {
			t.Errorf("accepted %+v", v)
		}
	}
}
