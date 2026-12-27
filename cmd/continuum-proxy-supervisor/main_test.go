package main_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	supervisor "github.com/walzen-group/continuum-proxy/cmd/continuum-proxy-supervisor"
	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestSupervisor_ProbeRollback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell payload")
	}
	root := t.TempDir()
	script := `#!/bin/sh
[ "$1" = probe ] || exit 2
echo '{"version":"v1","checks":{"sandbox":true}}'`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, script) }))
	defer srv.Close()
	var old string
	for _, v := range []string{"v1", "v2"} {
		u := protocol.UpdateAvailable{Version: v, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(script))), ReleaseURL: srv.URL}
		data, _ := json.Marshal(u)
		if e := os.WriteFile(filepath.Join(root, "update.json"), data, 0600); e != nil {
			t.Fatal(e)
		}
		_, err := supervisor.Update(t.Context(), root)
		if (err == nil) != (v == "v1") {
			t.Fatal(v, err)
		}
		link, e := os.Readlink(filepath.Join(root, "bin", "continuum-proxy"))
		if e != nil || old != "" && old != link {
			t.Fatal(old, link, e)
		}
		old = link
	}
}

func TestSupervisor_CrashRestart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell payload")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "test")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho crash >> \"$3/count\"\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- supervisor.Supervise(ctx, root, bin, time.Minute) }()
	for {
		select {
		case e := <-done:
			t.Fatal(e)
		case <-time.After(50 * time.Millisecond):
			data, _ := os.ReadFile(filepath.Join(root, "count"))
			if string(data) == "crash\ncrash\n" {
				cancel()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				return
			}
		}
	}
}
