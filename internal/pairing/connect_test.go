package pairing

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/config"
	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

type fakePairingServer struct {
	mu           sync.Mutex
	caCert       *x509.Certificate
	caKey        ed25519.PrivateKey
	caPEM        string
	server       *httptest.Server
	modeSeen     string
	code         string
	csrBound     string
	confirmed    bool
	cancelled    bool
	expired      bool
	completeHits int
	seenBodies   []string
	onFirstBind  func()
}

func newFakePairingServer(t *testing.T) *fakePairingServer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test CA"},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))

	f := &fakePairingServer{caCert: caCert, caKey: priv, caPEM: caPEM}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /proxy/pair/start", f.handleStart)
	mux.HandleFunc("POST /proxy/pair/complete", f.handleComplete)
	f.server = httptest.NewTLSServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakePairingServer) handleStart(w http.ResponseWriter, r *http.Request) {
	var req v1.StartPairingRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.modeSeen = r.URL.Query().Get("mode")
	f.code = "ABCDEF-123456"
	f.csrBound = ""
	f.completeHits = 0
	code := f.code
	expired := f.expired
	f.mu.Unlock()

	exp := time.Now().Add(5 * time.Minute)
	if expired {
		exp = time.Now().Add(-time.Second)
	}
	_ = json.NewEncoder(w).Encode(v1.StartPairingResponse{
		Code:       code,
		BrowserURL: f.server.URL + "/status/?tab=proxies&pair=" + code,
		ExpiresAt:  exp,
	})
}

func (f *fakePairingServer) handleComplete(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r.Body)
	var req v1.CompletePairingRequest
	if err := json.Unmarshal(buf.Bytes(), &req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.seenBodies = append(f.seenBodies, buf.String())
	f.completeHits++
	hits := f.completeHits
	if f.cancelled || f.expired || req.Code != f.code {
		f.mu.Unlock()
		http.Error(w, "invalid, used or expired pairing code", http.StatusGone)
		return
	}
	if f.csrBound == "" {
		f.csrBound = req.CSR
		cb := f.onFirstBind
		if cb != nil {
			f.onFirstBind = nil
			f.mu.Unlock()
			cb()
			f.mu.Lock()
		}
	} else if f.csrBound != req.CSR {
		f.mu.Unlock()
		http.Error(w, "csr mismatch", http.StatusGone)
		return
	}
	if !f.confirmed || hits == 1 {
		f.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		return
	}
	f.mu.Unlock()

	block, _ := pem.Decode([]byte(req.CSR))
	if block == nil {
		http.Error(w, "bad csr", http.StatusBadRequest)
		return
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || csr.CheckSignature() != nil {
		http.Error(w, "invalid csr", http.StatusBadRequest)
		return
	}
	now := time.Now()
	certTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "birch-id"},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, certTmpl, f.caCert, csr.PublicKey, f.caKey)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	_ = json.NewEncoder(w).Encode(v1.CompletePairingResponse{
		MachineID:     "birch-id",
		ClientCertPEM: certPEM,
		CACertPEM:     f.caPEM,
		DaemonURL:     f.server.URL + "/proxy",
	})
}

func TestPairingConnectBrowserAndHeadless(t *testing.T) {
	t.Run("browser binds CSR before confirm and preserves proxy.toml grants", func(t *testing.T) {
		srv := newFakePairingServer(t)
		root := t.TempDir()
		existing := &config.Config{
			Root:        root,
			MachineName: "Old",
			Projects: map[string]config.ProjectConfig{
				"atlas": {AllowedRoles: []string{"coder"}, Capabilities: []string{"git"}, CheckoutPath: "/repos/atlas"},
			},
		}
		if err := config.Save(filepath.Join(root, "proxy.toml"), existing); err != nil {
			t.Fatal(err)
		}

		srv.onFirstBind = func() {
			// Simulate user confirming in Walzen right after CSR is bound.
			srv.mu.Lock()
			srv.confirmed = true
			srv.mu.Unlock()
		}

		var out bytes.Buffer
		var openedURL string
		res, err := Connect(t.Context(), Options{
			Root:         root,
			DaemonURL:    srv.server.URL + "/proxy",
			MachineName:  "Birch",
			PollInterval: 5 * time.Millisecond,
			Client:       srv.server.Client(),
			Out:          &out,
			OpenBrowser:  func(u string) error { openedURL = u; return nil },
		})
		if err != nil {
			t.Fatalf("browser connect failed: %v", err)
		}
		if srv.modeSeen != ModeBrowser {
			t.Fatalf("mode=%q, want browser", srv.modeSeen)
		}
		if srv.completeHits < 2 {
			t.Fatalf("expected initial CSR bind + poll retry, got %d hits", srv.completeHits)
		}
		if openedURL == "" || !strings.Contains(out.String(), openedURL) {
			t.Fatalf("expected printed browser URL %q in output %q", openedURL, out.String())
		}
		if res.MachineID != "birch-id" {
			t.Fatalf("machine_id=%q, want birch-id", res.MachineID)
		}
		for _, body := range srv.seenBodies {
			if strings.Contains(body, "PRIVATE KEY") {
				t.Fatal("private key leaked in pairing request")
			}
		}
		keyInfo, err := os.Stat(res.KeyPath)
		if err != nil || keyInfo.Mode().Perm() != 0o600 {
			t.Fatalf("key mode=%v err=%v", keyInfo.Mode().Perm(), err)
		}
		certInfo, err := os.Stat(res.CertPath)
		if err != nil || certInfo.Mode().Perm() != 0o600 {
			t.Fatalf("cert mode=%v err=%v", certInfo.Mode().Perm(), err)
		}
		cfg, err := config.Load(res.ConfigPath)
		if err != nil {
			t.Fatalf("load saved proxy.toml: %v", err)
		}
		if cfg.MachineName != "Birch" || len(cfg.Projects["atlas"].AllowedRoles) != 1 {
			t.Fatalf("unexpected saved config: %+v", cfg)
		}
	})

	t.Run("headless retries wrong code and handles ECDSA keypair", func(t *testing.T) {
		srv := newFakePairingServer(t)
		srv.mu.Lock()
		srv.code = "GOOD-1111"
		srv.confirmed = true
		srv.mu.Unlock()
		root := t.TempDir()

		retries := 0
		res, err := Connect(t.Context(), Options{
			Root:         root,
			DaemonURL:    srv.server.URL + "/proxy",
			MachineName:  "Cedar",
			Headless:     true,
			Code:         "WRONG-0000",
			KeyType:      "ecdsa",
			MaxRetries:   2,
			PollInterval: 5 * time.Millisecond,
			Client:       srv.server.Client(),
			OnRetry: func(_ context.Context, cause error) (string, error) {
				retries++
				if !errors.Is(cause, ErrCodeInvalid) {
					return "", cause
				}
				return "GOOD-1111", nil
			},
		})
		if err != nil {
			t.Fatalf("headless retry failed: %v", err)
		}
		if retries != 1 || res.MachineID != "birch-id" {
			t.Fatalf("retries=%d machine=%q", retries, res.MachineID)
		}
	})

	t.Run("headless reports expiry and cancellation cleanly", func(t *testing.T) {
		srv := newFakePairingServer(t)
		srv.mu.Lock()
		srv.expired = true
		srv.mu.Unlock()
		root := t.TempDir()

		_, err := Connect(t.Context(), Options{
			Root:         root,
			DaemonURL:    srv.server.URL + "/proxy",
			MachineName:  "Ash",
			Headless:     true,
			PollInterval: 5 * time.Millisecond,
			Client:       srv.server.Client(),
		})
		if !errors.Is(err, ErrExpired) {
			t.Fatalf("got %v, want ErrExpired", err)
		}
		if _, statErr := os.Stat(filepath.Join(StateDir(root), "client.crt")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("client.crt should not exist after expired pairing")
		}

		srv2 := newFakePairingServer(t)
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			time.Sleep(15 * time.Millisecond)
			cancel()
		}()
		_, err = Connect(ctx, Options{
			Root:         t.TempDir(),
			DaemonURL:    srv2.server.URL + "/proxy",
			MachineName:  "Ash",
			Headless:     true,
			PollInterval: 5 * time.Millisecond,
			Client:       srv2.server.Client(),
		})
		if !errors.Is(err, ErrCancelled) {
			t.Fatalf("got %v, want ErrCancelled", err)
		}
	})
}
