package tunnel_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/walzen-group/continuum-proxy/internal/tunnel"
	"github.com/walzen-group/continuum-proxy/protocol"
)

type echo struct{}

func (echo) Exchange(ctx context.Context, p protocol.Payload, upload func(func(protocol.Payload) error) error, consume func(protocol.Payload) (bool, error)) error {
	req := p.(protocol.HTTPRequest)
	if req.Path != "/api/v1/a%2Fb" || req.Query != "a=1&a=2" || req.Headers["X-Continuum-Secret"][0] != "key" || req.Target != protocol.TargetAPI {
		return fmt.Errorf("wrong tunnel request")
	}
	if _, err := consume(&protocol.HTTPResponse{StatusCode: 201, More: true, Headers: map[string][]string{"Set-Cookie": {"a", "b"}}}); err != nil {
		return err
	}
	return upload(func(v protocol.Payload) error { c := v.(protocol.HTTPChunk); _, e := consume(&c); return e })
}

func TestBridge_BinaryStreaming(t *testing.T) {
	b, err := tunnel.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	b.Attach(echo{})
	data := bytes.Repeat([]byte{0, 255, 2}, 100000)
	req, err := http.NewRequest("POST", b.API+"/api/v1/a%2Fb?a=1&a=2", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Continuum-Secret", "key")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	got, err := io.ReadAll(res.Body)
	if err != nil || !bytes.Equal(got, data) || res.StatusCode != 201 || len(res.Header.Values("Set-Cookie")) != 2 {
		t.Fatal(res.Status, len(got), err)
	}
}

func TestModule_LocalAuth(t *testing.T) {
	key := filepath.Join(t.TempDir(), "key")
	if e := os.WriteFile(key, []byte("secret\n"), 0600); e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Key") != "secret" || r.URL.Path != "/schema.json" {
			t.Error(r.URL.Path)
		}
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	m := tunnel.Modules{{Name: "image", ServiceURL: server.URL, OpenAPIPath: "/schema.json", AuthHeader: "X-Key", AuthKeyFile: key}}
	var raw []byte
	err := m.Serve(t.Context(), protocol.HTTPRequest{Target: protocol.TargetModule, Module: "image", Method: "GET", Path: "/openapi.json"}, func(v protocol.Payload) error {
		if chunk, ok := v.(protocol.HTTPChunk); ok {
			raw = append(raw, chunk.Body...)
		}
		return nil
	})
	if err != nil || string(raw) != "ok" {
		t.Fatal(string(raw), err)
	}
}
