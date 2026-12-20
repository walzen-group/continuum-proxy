package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// A nonzero verb status and exact argv must survive both transports.
func TestCLIForwarderPreservesAuthAndStatus(t *testing.T) {
	key := filepath.Join(t.TempDir(), "session")
	if err := os.WriteFile(key, []byte("example\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONTINUUM_SESSION", "42")
	t.Setenv("CONTINUUM_SECRET_FILE", key)
	args := []string{"task", "note", "abc", "--text", "a b\nc", "", "--"}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Args []string }
		if r.Method != "POST" || r.URL.Path != "/v1/cli" || r.Header.Get("Continuum-Session") != "42" || r.Header.Get("Continuum-Secret") != "example" || json.NewDecoder(r.Body).Decode(&body) != nil || !reflect.DeepEqual(body.Args, args) {
			t.Error("changed request or missing credentials")
		}
		w.Header().Set("Continuum-Exit-Code", "17")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte("no\x00\n"))
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()
	socket := filepath.Join(t.TempDir(), "bridge")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := http.Server{Handler: handler}
	go server.Serve(l)
	defer server.Close()
	for _, addr := range []string{ts.URL, "unix://" + socket} {
		t.Setenv("CONTINUUM_URL", addr)
		var out bytes.Buffer
		code, err := forward(t.Context(), args, &out)
		if err != nil || code != 17 || out.String() != "no\x00\n" {
			t.Fatalf("code %d: %q %v", code, out.String(), err)
		}
	}
}
