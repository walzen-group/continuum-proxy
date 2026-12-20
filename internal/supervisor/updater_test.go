package supervisor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func releaseArchive(t *testing.T, commit, functions string) []byte {
	t.Helper()
	script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = serve ]; then
  [ -s state/proxy/probe-report.json ] || exit 2
  echo ready > restarted
  exec sleep 8
fi
[ "$1" = probe ] || exit 1
echo '{"commit":"%s","available_functions":%s}'
`, commit, functions)
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0755}); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "./continuum-proxy", Mode: 0755, Size: int64(len(script))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(script)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// A corrupt download never runs. After a bad upgrade, report the restored
// executable's real capabilities, not the candidate's claims.
func TestSupervisorChecksumStageProbeAndRollback(t *testing.T) {
	root := t.TempDir()
	old, good, bad := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	releases := map[string][]byte{old: releaseArchive(t, old, `["start"]`), good: releaseArchive(t, good, `["start","prompt"]`), bad: releaseArchive(t, bad, `["other"]`)}
	corrupt := strings.Repeat("d", 40)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if len(parts) != 2 {
			http.NotFound(w, r)
			return
		}
		data := releases[parts[0]]
		if parts[0] == corrupt {
			data = releases[good]
		}
		switch parts[1] {
		case "SHA256SUMS":
			fmt.Fprintf(w, "%x  %s\n", sha256.Sum256(data), archiveName())
		case archiveName():
			if parts[0] == corrupt {
				w.Write([]byte("broken"))
			}
			w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	u := Updater{Root: root, Client: srv.Client()}
	apply := func(commit string, required ...string) (ProbeOutcome, error) {
		return u.Apply(t.Context(), commit, srv.URL+"/"+commit, required)
	}
	if _, err := apply(old, "start"); err != nil {
		t.Fatal(err)
	}
	fixed, err := apply(good, "start", "prompt")
	if err != nil || fixed.Commit != good || len(fixed.MissingFunctions) != 0 || !slices.Contains(fixed.AvailableFunctions, "prompt") {
		t.Fatalf("repair %+v %v", fixed, err)
	}
	if _, err := os.Stat(filepath.Join(root, "versions", good+".staging")); !os.IsNotExist(err) {
		t.Fatal("staging directory remains")
	}
	for _, target := range []string{bad, corrupt} {
		result, err := apply(target, "start", "prompt", "compact")
		if err == nil || result.Err == nil || !result.RolledBack || result.Commit != good || !slices.Equal(result.AvailableFunctions, []string{"start", "prompt"}) || !slices.Equal(result.MissingFunctions, []string{"compact"}) {
			t.Fatalf("rollback %+v %v", result, err)
		}
		if target == corrupt && !strings.Contains(err.Error(), "checksum") {
			t.Fatal(err)
		}
		current, err := filepath.EvalSymlinks(filepath.Join(root, "current"))
		if err != nil || current != filepath.Join(root, "versions", good) {
			t.Fatalf("current %s %v", current, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "versions", corrupt)); !os.IsNotExist(err) {
		t.Fatal("installed unverified archive")
	}
}
