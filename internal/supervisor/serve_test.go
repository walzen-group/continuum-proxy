package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

// Only a successful, queued update replaces the live serve child. Its
// successor can read the capability report before reconnecting to Main.
func TestServeRestartsAfterApprovedUpdate(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, "old")
	if err := os.Mkdir(old, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(old, filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
[ "$1" = serve ] || exit 1
echo ready > started
exec sleep 8
`
	if err := os.WriteFile(filepath.Join(old, "continuum-proxy"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	target := strings.Repeat("a", 40)
	archive := releaseArchive(t, target, `["ready"]`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/SHA256SUMS" {
			fmt.Fprintf(w, "%x  %s\n", sha256.Sum256(archive), archiveName())
			return
		}
		w.Write(archive)
	}))
	defer srv.Close()
	u := Updater{Root: root, Client: srv.Client()}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- u.Serve(ctx, 20*time.Millisecond) }()
	for _, name := range []string{"started", "restarted"} {
		for {
			if _, err := os.Stat(filepath.Join(root, name)); err == nil {
				break
			}
			select {
			case err := <-done:
				t.Fatalf("serve stopped before %s: %v", name, err)
			case <-time.After(10 * time.Millisecond):
			}
		}
		if name == "started" {
			if err := RequestUpdate(root, v1.UpdateCommand{TargetCommit: target, ReleaseURL: srv.URL, RequiredFunctions: []string{"ready"}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "state", "proxy", "probe-report.json"))
	var report v1.ProbeReport
	if err != nil || json.Unmarshal(data, &report) != nil || report.Commit != target || report.Error != "" {
		t.Fatalf("report %s, %v", data, err)
	}
}
