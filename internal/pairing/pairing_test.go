package pairing_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/walzen-group/continuum-proxy/internal/pairing"
	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestPair_MutualTLS(t *testing.T) {
	root := t.TempDir()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	ws := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.Version != tls.VersionTLS13 || len(r.TLS.VerifiedChains) == 0 {
			t.Error("missing client identity")
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		if err := conn.Write(r.Context(), websocket.MessageText, []byte("paired")); err != nil {
			t.Error(err)
		}
	}))
	ws.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	ws.StartTLS()
	defer ws.Close()
	certPEM := func(der []byte) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
	var attempts atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			t.Error(r.Method)
		}
		switch r.URL.Path {
		case "/api/v1/proxies/pair/start":
			var s protocol.PairStartRequest
			if json.NewDecoder(r.Body).Decode(&s) != nil || s.Mode != protocol.PairBrowser || s.MachineName != "desk" || r.Header.Get("Authorization") != "Bearer operator" {
				t.Error(s)
			}
			json.NewEncoder(w).Encode(protocol.PairStartResponse{Code: "123", BrowserURL: "https://main/approve", ExpiresAt: time.Now().Add(time.Minute)})
		case "/api/v1/proxies/pair/complete":
			var req protocol.PairCompleteRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Code != "123" || strings.Contains(req.CSR, "PRIVATE") || r.Header.Get("Authorization") != "" {
				t.Error("bad CSR request")
				return
			}
			if attempts.Add(1) == 1 {
				w.WriteHeader(202)
				return
			}
			block, _ := pem.Decode([]byte(req.CSR))
			if block == nil {
				t.Error("no CSR")
				return
			}
			csr, e := x509.ParseCertificateRequest(block.Bytes)
			if e != nil || csr.CheckSignature() != nil || csr.Subject.CommonName != "desk" {
				t.Error(e)
				return
			}
			leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: csr.Subject, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
			signed, e := x509.CreateCertificate(rand.Reader, leaf, ca, csr.PublicKey, key)
			if e != nil {
				t.Error(e)
				return
			}
			json.NewEncoder(w).Encode(protocol.PairCompleteResponse{MachineID: "m", DaemonURL: "wss" + strings.TrimPrefix(ws.URL, "https"), ClientCertPEM: certPEM(signed), CACertPEM: certPEM(der) + certPEM(ws.Certificate().Raw)})
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer srv.Close()
	notified := false
	opts := pairing.Options{Client: srv.Client(), Root: root, URL: srv.URL, Mode: protocol.PairBrowser, Name: "desk", Token: "operator", Notify: func(r protocol.PairStartResponse) { notified = r.BrowserURL != "" }}
	if _, err := pairing.Pair(t.Context(), opts); err != nil || !notified {
		t.Fatal(err)
	}
	id, err := pairing.Load(root)
	if err != nil || id.MachineID != "m" {
		t.Fatal(id, err)
	}
	for _, name := range []string{"pairing.json", id.Generation + "/client.key", id.Generation + "/client.crt", id.Generation + "/ca.crt"} {
		st, err := os.Stat(filepath.Join(root, "state", name))
		if err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0600 {
			t.Fatal(name, err)
		}
	}
	client := http.Client{Transport: &http.Transport{TLSClientConfig: id.TLS}}
	defer client.CloseIdleConnections()
	conn, _, err := websocket.Dial(t.Context(), id.URL, &websocket.DialOptions{HTTPClient: &client})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if _, b, err := conn.Read(t.Context()); err != nil || string(b) != "paired" {
		t.Fatal(string(b), err)
	}
	opts.Mode = protocol.PairEnv
	opts.Code = "123"
	opts.Notify = func(protocol.PairStartResponse) { t.Error("unexpected start") }
	next, err := pairing.Pair(t.Context(), opts)
	if err != nil || next.Generation == id.Generation {
		t.Fatal(err)
	}
}
