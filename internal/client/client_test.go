package client

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/walzen-group/continuum-proxy/internal/config"
	"github.com/walzen-group/continuum-proxy/internal/pairing"
	"github.com/walzen-group/continuum-proxy/internal/sandbox"
	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

func makeMTLSCerts(t *testing.T, machineID string) (serverTLS, clientTLS *tls.Config, caPEM, clientCertPEM, clientKeyPEM []byte) {
	t.Helper()
	now := time.Now()
	caPub, caPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test Proxy CA"},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, caPub, caPriv)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	pool := x509.NewCertPool()
	pool.AddCert(caCert)

	makeLeaf := func(cn string, isServer bool) tls.Certificate {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(time.Now().UnixNano()),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    now.Add(-time.Minute),
			NotAfter:     now.Add(24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
		}
		if isServer {
			tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
			tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
			tmpl.DNSNames = []string{"localhost"}
		} else {
			tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, pub, caPriv)
		if err != nil {
			t.Fatal(err)
		}
		keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			t.Fatal(err)
		}
		cPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		kPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
		if !isServer {
			clientCertPEM = cPEM
			clientKeyPEM = kPEM
		}
		pair, err := tls.X509KeyPair(cPEM, kPEM)
		if err != nil {
			t.Fatal(err)
		}
		return pair
	}

	srvCert := makeLeaf("127.0.0.1", true)
	cliCert := makeLeaf(machineID, false)
	serverTLS = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{srvCert},
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	clientTLS = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cliCert},
		RootCAs:      pool,
	}
	return serverTLS, clientTLS, caPEM, clientCertPEM, clientKeyPEM
}

func TestWebSocketCLIForwardingAndAttachmentTransfer(t *testing.T) {
	root := t.TempDir()
	srvTLS, cliTLS, caPEM, certPEM, keyPEM := makeMTLSCerts(t, "birch-1")
	stateDir := pairing.StateDir(root)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "ca.crt"), caPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "client.crt"), certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "client.key"), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var gotHello v1.Hello
	var gotCLIReq v1.CLIForwardRequest
	var gotProbeReports []v1.ProbeReport
	helloReady := make(chan struct{}, 4)
	probeReady := make(chan struct{}, 4)
	serverAttDone := make(chan v1.AttachmentTransfer, 2)

	attStore := NewAttachmentStore(root)
	payloadBytes := []byte("hello attachment\n")
	sum := sha256.Sum256(payloadBytes)
	payloadSHA := hex.EncodeToString(sum[:])

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/proxy/ws" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Origin") != "" {
			http.Error(w, "origin rejected", http.StatusForbidden)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()

		var env v1.Envelope
		if err := wsjson.Read(ctx, conn, &env); err != nil {
			return
		}
		if env.Kind != v1.KindHello {
			return
		}
		var hello v1.Hello
		if err := json.Unmarshal(env.Payload, &hello); err != nil {
			return
		}
		mu.Lock()
		gotHello = hello
		mu.Unlock()
		ackBytes, _ := json.Marshal(v1.HelloAck{ServerVersion: v1.Version, ExpectedRevision: 5})
		_ = wsjson.Write(ctx, conn, v1.Envelope{Version: v1.Version, ID: env.ID, Kind: v1.KindHelloAck, Payload: ackBytes})
		select {
		case helloReady <- struct{}{}:
		default:
		}

		// Push an attachment to_proxy immediately and verify ack.
		attBytes, _ := json.Marshal(v1.AttachmentTransfer{
			Room:          "atlas",
			Name:          "shot.txt",
			Direction:     "to_proxy",
			SHA256:        payloadSHA,
			ContentBase64: base64.StdEncoding.EncodeToString(payloadBytes),
		})
		_ = wsjson.Write(ctx, conn, v1.Envelope{Version: v1.Version, ID: "att-to-proxy", Kind: v1.KindAttachmentTransfer, Payload: attBytes})

		for {
			var frame v1.Envelope
			if err := wsjson.Read(ctx, conn, &frame); err != nil {
				return
			}
			switch frame.Kind {
			case v1.KindCLIForwardRequest:
				var cliReq v1.CLIForwardRequest
				_ = json.Unmarshal(frame.Payload, &cliReq)
				mu.Lock()
				gotCLIReq = cliReq
				mu.Unlock()
				respBytes, _ := json.Marshal(v1.CLIForwardResponse{
					Status:  http.StatusOK,
					Headers: map[string][]string{"Continuum-Exit-Code": {"7"}, "X-Test": {"verbatim"}},
					Body:    []byte("queue output\n"),
				})
				_ = wsjson.Write(ctx, conn, v1.Envelope{Version: v1.Version, ID: frame.ID, Kind: v1.KindCLIForwardResponse, Payload: respBytes})
			case v1.KindAttachmentTransfer:
				var att v1.AttachmentTransfer
				_ = json.Unmarshal(frame.Payload, &att)
				if frame.ID == "att-to-proxy" {
					serverAttDone <- att
				} else {
					_ = wsjson.Write(ctx, conn, v1.Envelope{Version: v1.Version, ID: frame.ID, Kind: v1.KindAttachmentTransfer, Payload: frame.Payload})
				}
			case v1.KindProbeReport:
				var rep v1.ProbeReport
				_ = json.Unmarshal(frame.Payload, &rep)
				mu.Lock()
				gotProbeReports = append(gotProbeReports, rep)
				mu.Unlock()
				select {
				case probeReady <- struct{}{}:
				default:
				}
			}
		}
	}))
	srv.TLS = srvTLS
	srv.StartTLS()
	defer srv.Close()

	cfg := &config.Config{
		Root:        root,
		MachineName: "Birch",
		DaemonURL:   srv.URL + "/proxy",
		MTLS: config.MTLS{
			CertFile: "state/proxy/client.crt",
			KeyFile:  "state/proxy/client.key",
			CAFile:   "state/proxy/ca.crt",
		},
		Projects: map[string]config.ProjectConfig{
			"atlas": {AllowedRoles: []string{"coder"}, Capabilities: []string{"git"}},
		},
	}

	wsClient, err := New(Options{
		Config:            cfg,
		MachineID:         "birch-1",
		Commit:            "deadbeef",
		TLSConfig:         cliTLS,
		InitialBackoff:    10 * time.Millisecond,
		MaxBackoff:        50 * time.Millisecond,
		ProbePollInterval: 15 * time.Millisecond,
		Handlers: Handlers{
			AppliedRevision: func() int64 { return 5 },
			Logins: func(context.Context) []v1.ProviderLogin {
				return []v1.ProviderLogin{{Provider: "claude", AccountID: "claude:acct-1", SignedIn: true, AvailableModels: []string{"sonnet"}}}
			},
			Attachment: func(_ context.Context, transfer v1.AttachmentTransfer) (v1.AttachmentTransfer, error) {
				return attStore.Handle(transfer)
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = wsClient.Run(ctx) }()

	select {
	case <-helloReady:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Hello")
	}
	mu.Lock()
	if gotHello.MachineID != "birch-1" || gotHello.Commit != "deadbeef" || !slices.Contains(gotHello.Functions, "cli_forward") {
		mu.Unlock()
		t.Fatalf("unexpected hello: %+v", gotHello)
	}
	mu.Unlock()

	select {
	case ack := <-serverAttDone:
		if ack.SHA256 != payloadSHA || ack.Room != "atlas" || ack.Name != "shot.txt" {
			t.Fatalf("unexpected attachment ack: %+v", ack)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for attachment transfer ack")
	}
	// Verify round-trip from_proxy read and SHA-256 tamper rejection.
	fromProxy, err := attStore.Handle(v1.AttachmentTransfer{Room: "atlas", Name: "shot.txt", Direction: "from_proxy"})
	if err != nil || fromProxy.SHA256 != payloadSHA || fromProxy.ContentBase64 != base64.StdEncoding.EncodeToString(payloadBytes) {
		t.Fatalf("from_proxy failed: %+v %v", fromProxy, err)
	}
	if _, err := attStore.Handle(v1.AttachmentTransfer{Room: "atlas", Name: "bad.txt", Direction: "to_proxy", SHA256: "0000", ContentBase64: fromProxy.ContentBase64}); err == nil {
		t.Fatal("expected sha256 mismatch error")
	}
	if _, err := attStore.Handle(v1.AttachmentTransfer{Room: "../escape", Name: "x", Direction: "from_proxy"}); err == nil {
		t.Fatal("expected room traversal refusal")
	}

	// Verify outbound SendAttachment over WebSocket.
	sentAck, err := wsClient.SendAttachment(ctx, fromProxy)
	if err != nil || sentAck.SHA256 != payloadSHA {
		t.Fatalf("SendAttachment failed: %+v %v", sentAck, err)
	}

	// Start local Unix socket bridge in a short directory (Linux sun_path is 108 bytes).
	sockDir := t.TempDir()
	if len(filepath.Join(sockDir, "cli.sock")) > 95 {
		sockDir, err = os.MkdirTemp("/tmp", "cp-sock-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	}
	sockPath := filepath.Join(sockDir, "cli.sock")
	bridge, err := NewBridge("unix://"+sockPath, wsClient)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = bridge.Serve(ctx) }()

	unixClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
			},
		},
	}
	// Missing auth headers must be rejected locally.
	unauthReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/v1/cli", bytes.NewReader([]byte(`{"args":["queue"]}`)))
	unauthResp, err := unixClient.Do(unauthReq)
	if err != nil {
		t.Fatal(err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without session headers, got %d", unauthResp.StatusCode)
	}

	cliReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/v1/cli", bytes.NewReader([]byte(`{"args":["queue","list"]}`)))
	cliReq.Header.Set("Content-Type", "application/json")
	cliReq.Header.Set("Continuum-Session", "42")
	cliReq.Header.Set("Continuum-Secret", "secret-42")
	resp, err := unixClient.Do(cliReq)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Continuum-Exit-Code") != "7" || resp.Header.Get("X-Test") != "verbatim" || string(body) != "queue output\n" {
		t.Fatalf("unexpected bridge response: status=%d headers=%v body=%q", resp.StatusCode, resp.Header, body)
	}
	mu.Lock()
	if gotCLIReq.Path != "/v1/cli" || gotCLIReq.Method != http.MethodPost || string(gotCLIReq.Body) != `{"args":["queue","list"]}` {
		mu.Unlock()
		t.Fatalf("unexpected forwarded CLI request: %+v", gotCLIReq)
	}
	mu.Unlock()

	// Verify updated probe-report.json is pushed even without a reconnect.
	probeBytes, _ := json.Marshal(v1.ProbeReport{Commit: "deadbeef", AvailableFunctions: ProbeFunctions(), RolledBack: true, Error: "update failed"})
	if err := os.WriteFile(filepath.Join(stateDir, "probe-report.json"), probeBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-probeReady:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for probe-report.json push without reconnect")
	}
	mu.Lock()
	if len(gotProbeReports) == 0 || !gotProbeReports[len(gotProbeReports)-1].RolledBack {
		mu.Unlock()
		t.Fatalf("expected rolled_back probe report, got %+v", gotProbeReports)
	}
	mu.Unlock()

	// Also refuse non-loopback bridge listeners.
	if _, err := NewBridge("http://0.0.0.0:9999", wsClient); err == nil {
		t.Fatal("expected non-loopback bridge address refusal")
	}
}

func TestProbesTranscriptReviewAndCheckPath(t *testing.T) {
	root := t.TempDir()
	seats := filepath.Join(root, "state", "seats")
	seat := filepath.Join(seats, "session-42")
	if err := os.MkdirAll(seat, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seat, "transcript.log"), []byte("line1\nline2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr := ReadTranscript(t.Context(), seats, v1.TranscriptRequest{SessionID: 42, Offset: 6}, func(int64, string) (string, error) {
		return "session-42/transcript.log", nil
	})
	if tr.Error != "" || string(tr.Content) != "line2\n" || tr.Offset != 12 {
		t.Fatalf("unexpected transcript: %+v", tr)
	}
	esc := ReadTranscript(t.Context(), seats, v1.TranscriptRequest{SessionID: 42}, func(int64, string) (string, error) {
		return "../proxy/client.key", nil
	})
	if esc.Error == "" {
		t.Fatal("expected transcript traversal refusal")
	}

	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	runGit("init")
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("Run go test.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "AGENTS.md")
	runGit("commit", "-m", "init")
	if err := os.WriteFile(filepath.Join(repo, "note.md"), []byte("second\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "note.md")
	runGit("commit", "-m", "add note")

	rev := CollectReviewProbe(t.Context(), v1.ReviewProbeRequest{Folder: repo}, []string{repo})
	if rev.Error != "" || rev.Head == "" || rev.Parent == "" || rev.Rules != "Run go test." || len(rev.History) < 2 {
		t.Fatalf("unexpected review probe: %+v", rev)
	}
	denied := CollectReviewProbe(t.Context(), v1.ReviewProbeRequest{Folder: repo}, []string{filepath.Join(root, "other")})
	if denied.Error == "" {
		t.Fatal("expected review probe outside allowedRoots refusal")
	}

	if err := config.Save(filepath.Join(root, "proxy.toml"), &config.Config{Root: root, MachineName: "Birch"}); err != nil {
		t.Fatal(err)
	}
	chk := CheckPath(sandbox.Policy{Root: root, MachineName: "Birch"}, nil, v1.CheckPathRequest{Op: "read", Path: filepath.Join(t.TempDir(), "secret.txt")})
	if chk.Allowed || chk.BlockingSource != "proxy.toml" || chk.ProposedTOMLEdit == "" {
		t.Fatalf("unexpected check_path response: %+v", chk)
	}
}
