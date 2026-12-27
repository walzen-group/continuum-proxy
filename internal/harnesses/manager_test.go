package harnesses_test

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/walzen-group/continuum-proxy/internal/harnesses"
)

func TestInstall_FailedRollback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell payload")
	}
	const good = "#!/bin/sh\necho v1\n"
	const bad = "#!/bin/sh\nexit 1\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			fmt.Fprint(w, bad)
		} else {
			fmt.Fprint(w, good)
		}
	}))
	defer srv.Close()
	m := harnesses.Manager{Root: t.TempDir(), Sources: map[string]harnesses.Source{}}
	for _, name := range harnesses.Names {
		m.Sources[name] = harnesses.Source{URL: srv.URL, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(good)))}
		path, err := m.Ensure(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		target, err := os.Readlink(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, hash := range []string{strings.Repeat("0", 64), fmt.Sprintf("%x", sha256.Sum256([]byte(bad)))} {
			m.Sources[name] = harnesses.Source{URL: srv.URL + "/bad", SHA256: hash}
			if _, err = m.Ensure(t.Context(), name); err == nil {
				t.Error("accepted broken binary")
			}
			if link, e := os.Readlink(path); e != nil || link != target {
				t.Fatal(name, link, e)
			}
		}
	}
}
