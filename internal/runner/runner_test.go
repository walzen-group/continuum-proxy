package runner_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/harnesses"
	"github.com/walzen-group/continuum-proxy/internal/runner"
	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestStop_StuckLaunch(t *testing.T) {
	entered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-r.Context().Done() }))
	defer srv.Close()
	root := t.TempDir()
	r := runner.Runner{Root: root, Harnesses: &harnesses.Manager{Root: root, Sources: map[string]harnesses.Source{"pi": {URL: srv.URL, SHA256: "0000000000000000000000000000000000000000000000000000000000000000"}}}}
	defer r.Close()
	done := make(chan error, 1)
	go func() {
		_, e := r.Handle(t.Context(), &protocol.SessionLaunch{SessionID: "job", Mode: protocol.ModeAutonomous, Role: "dev", Harness: "pi"})
		done <- e
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("launch not started")
	}
	reply, err := r.Handle(t.Context(), &protocol.SessionStop{SessionID: "job"})
	if err != nil || reply.FrameType() != protocol.TypeAck {
		t.Fatal(reply, err)
	}
	if err := <-done; err == nil || r.Active() != 0 {
		t.Fatal(err, r.Active())
	}
}
