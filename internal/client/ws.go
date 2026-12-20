// Package client implements the mTLS WebSocket link, local CLI bridge, and local probes.
package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/walzen-group/continuum-proxy/internal/config"
	"github.com/walzen-group/continuum-proxy/internal/pairing"
	"github.com/walzen-group/continuum-proxy/internal/supervisor"
	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

const (
	maxWSReadLimit        = 64 << 20
	defaultInitialBackoff = 250 * time.Millisecond
	defaultMaxBackoff     = 30 * time.Second
	defaultRPCTimeout     = 2 * time.Minute
	defaultProbePoll      = 2 * time.Second
	maxConcurrentHandlers = 16
)

// Handlers handles RPC requests pushed from Main over the WebSocket.
type Handlers struct {
	OnHelloAck      func(context.Context, v1.HelloAck)
	OnDisconnect    func()
	Harness         func(context.Context, v1.HarnessRequest) v1.HarnessResponse
	Transcript      func(context.Context, v1.TranscriptRequest) v1.TranscriptResponse
	ReviewProbe     func(context.Context, v1.ReviewProbeRequest) v1.ReviewProbeResponse
	CheckPath       func(context.Context, v1.CheckPathRequest) v1.CheckPathResponse
	RoomSnapshot    func(context.Context, v1.RoomSnapshot) error
	RoomDetach      func(context.Context, v1.RoomDetachRequest) error
	HandoffSnapshot func(context.Context, v1.HandoffSnapshotRequest) v1.HandoffSnapshotResponse
	HandoffStage    func(context.Context, v1.HandoffStageRequest) v1.HandoffVerifyResponse
	Attachment      func(context.Context, v1.AttachmentTransfer) (v1.AttachmentTransfer, error)
	Update          func(context.Context, v1.UpdateCommand) v1.ProbeReport
	AppliedRevision func() int64
	Logins          func(context.Context) []v1.ProviderLogin
	ActiveSessions  func() []v1.SessionRef
}

// Options configures the mTLS WebSocket client.
type Options struct {
	Config            *config.Config
	MachineID         string
	Commit            string
	TLSConfig         *tls.Config
	WSURL             string
	InitialBackoff    time.Duration
	MaxBackoff        time.Duration
	RPCTimeout        time.Duration
	ProbePollInterval time.Duration
	Handlers          Handlers
}

// Client maintains one authenticated WebSocket connection to Main with backoff reconnect.
type Client struct {
	opts       Options
	machineID  string
	commit     string
	wsURL      string
	httpClient *http.Client

	connMu   sync.RWMutex
	conn     *activeConn
	connSeq  atomic.Int64
	lastSent atomic.Value // []byte of last published probe-report.json
}

type activeConn struct {
	ws      *websocket.Conn
	writeMu sync.Mutex
	pending sync.Map // envelope ID -> chan v1.Envelope
	done    chan struct{}
	seq     int64
}

// LoadMTLSTLSConfig builds a TLS 1.3 client configuration from proxy.toml
// and returns the machine ID from identity.json or the leaf certificate CN.
func LoadMTLSTLSConfig(cfg *config.Config) (*tls.Config, string, error) {
	resolve := func(p string) string {
		if p == "" || filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(cfg.Root, p)
	}
	certPath := resolve(cfg.MTLS.CertFile)
	keyPath := resolve(cfg.MTLS.KeyFile)
	caPath := resolve(cfg.MTLS.CAFile)
	if certPath == "" || keyPath == "" || caPath == "" {
		return nil, "", errors.New("proxy.toml mtls cert_file, key_file, and ca_file are required")
	}
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, "", fmt.Errorf("load client certificate: %w", err)
	}
	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		return nil, "", fmt.Errorf("read CA certificate: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return nil, "", errors.New("invalid CA certificate PEM")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, "", fmt.Errorf("parse leaf certificate: %w", err)
	}
	machineID := leaf.Subject.CommonName
	if id, err := pairing.LoadIdentity(cfg.Root); err == nil && id.MachineID != "" {
		machineID = id.MachineID
	}
	if machineID == "" {
		return nil, "", errors.New("could not determine machine_id from identity.json or client certificate")
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{pair},
		RootCAs:      roots,
	}, machineID, nil
}

// CapabilitiesFromConfig maps proxy.toml project grants into protocol v1 Hello capabilities.
func CapabilitiesFromConfig(cfg *config.Config) map[string]v1.ProjectCapability {
	out := make(map[string]v1.ProjectCapability, len(cfg.Projects))
	for name, p := range cfg.Projects {
		caps := slices.Clone(p.Capabilities)
		if caps == nil {
			caps = []string{}
		}
		roles := slices.Clone(p.AllowedRoles)
		if roles == nil {
			roles = []string{}
		}
		out[name] = v1.ProjectCapability{
			Project:      name,
			AllowedRoles: roles,
			Capabilities: caps,
			ReadPaths:    slices.Clone(p.ReadPaths),
			WritePaths:   slices.Clone(p.WritePaths),
		}
	}
	return out
}

// WebSocketURL converts Main's base HTTP(S) daemon URL into its /ws endpoint,
// preserving any configured path prefix.
func WebSocketURL(daemonURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(daemonURL))
	if err != nil || u.Hostname() == "" {
		return "", fmt.Errorf("invalid daemon URL %q", daemonURL)
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "wss", "ws":
	default:
		return "", fmt.Errorf("unsupported daemon URL scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/ws"
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

// New constructs a WebSocket client using proxy.toml and mTLS credentials.
func New(opts Options) (*Client, error) {
	if opts.Config == nil {
		return nil, errors.New("client config is required")
	}
	tlsCfg := opts.TLSConfig
	machineID := opts.MachineID
	if tlsCfg == nil || machineID == "" {
		loadedTLS, loadedID, err := LoadMTLSTLSConfig(opts.Config)
		if err != nil {
			return nil, err
		}
		if tlsCfg == nil {
			tlsCfg = loadedTLS
		}
		if machineID == "" {
			machineID = loadedID
		}
	}
	wsURL := opts.WSURL
	if wsURL == "" {
		var err error
		wsURL, err = WebSocketURL(opts.Config.DaemonURL)
		if err != nil {
			return nil, err
		}
	}
	if opts.InitialBackoff <= 0 {
		opts.InitialBackoff = defaultInitialBackoff
	}
	if opts.MaxBackoff <= 0 {
		opts.MaxBackoff = defaultMaxBackoff
	}
	if opts.RPCTimeout <= 0 {
		opts.RPCTimeout = defaultRPCTimeout
	}
	if opts.ProbePollInterval <= 0 {
		opts.ProbePollInterval = defaultProbePoll
	}
	commit := opts.Commit
	if commit == "" {
		commit = BuildCommit()
	}
	return &Client{
		opts:      opts,
		machineID: machineID,
		commit:    commit,
		wsURL:     wsURL,
		httpClient: &http.Client{
			Transport: &http.Transport{TLSClientConfig: tlsCfg},
		},
	}, nil
}

// MachineID returns this paired machine's authenticated ID.
func (c *Client) MachineID() string { return c.machineID }

// Connected reports whether an active WebSocket session is open.
func (c *Client) Connected() bool {
	c.connMu.RLock()
	defer c.connMu.RUnlock()
	return c.conn != nil
}

// Run connects and reconnects with exponential backoff until ctx is cancelled.
func (c *Client) Run(ctx context.Context) error {
	defer func() {
		if tr, ok := c.httpClient.Transport.(*http.Transport); ok {
			tr.CloseIdleConnections()
		}
	}()
	go c.watchProbeReport(ctx)
	backoff := c.opts.InitialBackoff
	for ctx.Err() == nil {
		err := c.runOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			log.Printf("continuum-proxy ws: %v; reconnecting in %s", err, backoff)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		backoff *= 2
		if backoff > c.opts.MaxBackoff {
			backoff = c.opts.MaxBackoff
		}
	}
	return nil
}

func (c *Client) runOnce(ctx context.Context) error {
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	ws, _, err := websocket.Dial(dialCtx, c.wsURL, &websocket.DialOptions{
		HTTPClient: c.httpClient,
	})
	cancel()
	if err != nil {
		return fmt.Errorf("dial %s: %w", c.wsURL, err)
	}
	ws.SetReadLimit(maxWSReadLimit)
	ac := &activeConn{
		ws:   ws,
		done: make(chan struct{}),
		seq:  c.connSeq.Add(1),
	}
	defer func() {
		close(ac.done)
		ws.CloseNow()
		c.connMu.Lock()
		wasCurrent := c.conn == ac
		if wasCurrent {
			c.conn = nil
		}
		c.connMu.Unlock()
		if wasCurrent && c.opts.Handlers.OnDisconnect != nil {
			c.opts.Handlers.OnDisconnect()
		}
	}()

	helloID := newEnvelopeID()
	hello := c.buildHello(ctx)
	if err := ac.write(ctx, helloID, v1.KindHello, hello); err != nil {
		return fmt.Errorf("send hello: %w", err)
	}
	ackCtx, ackCancel := context.WithTimeout(ctx, 15*time.Second)
	var ackEnv v1.Envelope
	err = wsjson.Read(ackCtx, ws, &ackEnv)
	ackCancel()
	if err != nil {
		return fmt.Errorf("read hello_ack: %w", err)
	}
	if ackEnv.Version != v1.Version || ackEnv.Kind != v1.KindHelloAck || ackEnv.ID != helloID {
		return fmt.Errorf("unexpected hello response: kind=%s id=%s", ackEnv.Kind, ackEnv.ID)
	}
	var ack v1.HelloAck
	if err := json.Unmarshal(ackEnv.Payload, &ack); err != nil {
		return fmt.Errorf("decode hello_ack: %w", err)
	}

	c.connMu.Lock()
	c.conn = ac
	c.connMu.Unlock()

	if c.opts.Handlers.OnHelloAck != nil {
		c.opts.Handlers.OnHelloAck(ctx, ack)
	}
	// Send any saved supervisor probe report on reconnect.
	if report, raw, ok := readSavedProbeReportRaw(c.opts.Config.Root); ok {
		c.lastSent.Store(raw)
		_ = ac.write(ctx, newEnvelopeID(), v1.KindProbeReport, report)
	}
	// Queue an update when HelloAck asks for a different commit or missing function.
	if shouldRequestUpdate(c.commit, hello.Functions, ack) {
		cmd := v1.UpdateCommand{
			TargetCommit:      ack.TargetCommit,
			ReleaseURL:        ack.TargetReleaseURL,
			RequiredFunctions: ack.RequiredFunctions,
		}
		if err := supervisor.RequestUpdate(c.opts.Config.Root, cmd); err != nil {
			log.Printf("continuum-proxy update queue: %v", err)
		}
	}

	slots := make(chan struct{}, maxConcurrentHandlers)
	for {
		var frame v1.Envelope
		if err := wsjson.Read(ctx, ws, &frame); err != nil {
			return err
		}
		if frame.Version != v1.Version || frame.ID == "" {
			continue
		}
		// Match replies for proxy-initiated RPCs first.
		if ch, ok := ac.pending.LoadAndDelete(frame.ID); ok {
			ch.(chan v1.Envelope) <- frame
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		go func(env v1.Envelope) {
			defer func() { <-slots }()
			c.handleFrame(ctx, ac, env)
		}(frame)
	}
}

func (c *Client) handleFrame(ctx context.Context, ac *activeConn, frame v1.Envelope) {
	switch frame.Kind {
	case v1.KindHarnessRequest:
		var req v1.HarnessRequest
		var res v1.HarnessResponse
		if err := json.Unmarshal(frame.Payload, &req); err != nil {
			res.Error = err.Error()
		} else if c.opts.Handlers.Harness == nil {
			res.Error = "harness handler unavailable"
		} else {
			res = c.opts.Handlers.Harness(ctx, req)
		}
		_ = ac.write(ctx, frame.ID, v1.KindHarnessResponse, res)

	case v1.KindTranscriptRequest:
		var req v1.TranscriptRequest
		var res v1.TranscriptResponse
		if err := json.Unmarshal(frame.Payload, &req); err != nil {
			res.Error = err.Error()
		} else if c.opts.Handlers.Transcript == nil {
			res.Error = "transcript handler unavailable"
		} else {
			res = c.opts.Handlers.Transcript(ctx, req)
		}
		_ = ac.write(ctx, frame.ID, v1.KindTranscriptResponse, res)

	case v1.KindReviewProbeRequest:
		var req v1.ReviewProbeRequest
		var res v1.ReviewProbeResponse
		if err := json.Unmarshal(frame.Payload, &req); err != nil {
			res.Error = err.Error()
		} else if c.opts.Handlers.ReviewProbe == nil {
			res.Error = "review probe handler unavailable"
		} else {
			res = c.opts.Handlers.ReviewProbe(ctx, req)
		}
		_ = ac.write(ctx, frame.ID, v1.KindReviewProbeResponse, res)

	case v1.KindCheckPathRequest:
		var req v1.CheckPathRequest
		var res v1.CheckPathResponse
		if err := json.Unmarshal(frame.Payload, &req); err != nil {
			res.BlockingSource = "protocol"
			res.BlockingRule = err.Error()
		} else if c.opts.Handlers.CheckPath == nil {
			res.BlockingSource = "proxy"
			res.BlockingRule = "check_path handler unavailable"
		} else {
			res = c.opts.Handlers.CheckPath(ctx, req)
		}
		_ = ac.write(ctx, frame.ID, v1.KindCheckPathResponse, res)

	case v1.KindRoomSnapshot:
		var req v1.RoomSnapshot
		if err := json.Unmarshal(frame.Payload, &req); err == nil && c.opts.Handlers.RoomSnapshot != nil {
			if err := c.opts.Handlers.RoomSnapshot(ctx, req); err != nil {
				log.Printf("continuum-proxy room_snapshot %s: %v", req.Room, err)
			}
		}
		_ = ac.write(ctx, frame.ID, v1.KindRoomSnapshot, v1.RoomSnapshot{Room: req.Room, Mode: req.Mode, ReadOnly: req.ReadOnly})

	case v1.KindRoomDetachRequest:
		var req v1.RoomDetachRequest
		if err := json.Unmarshal(frame.Payload, &req); err == nil && c.opts.Handlers.RoomDetach != nil {
			if err := c.opts.Handlers.RoomDetach(ctx, req); err != nil {
				log.Printf("continuum-proxy room_detach %s: %v", req.Room, err)
			}
		}
		_ = ac.write(ctx, frame.ID, v1.KindRoomDetachRequest, req)

	case v1.KindHandoffSnapshotRequest:
		var req v1.HandoffSnapshotRequest
		var res v1.HandoffSnapshotResponse
		if err := json.Unmarshal(frame.Payload, &req); err != nil {
			res.Error = err.Error()
		} else if c.opts.Handlers.HandoffSnapshot == nil {
			res.Project = req.Project
			res.AssignmentVersion = req.AssignmentVersion
			res.Error = "handoff snapshot handler unavailable"
		} else {
			res = c.opts.Handlers.HandoffSnapshot(ctx, req)
		}
		_ = ac.write(ctx, frame.ID, v1.KindHandoffSnapshotResponse, res)

	case v1.KindHandoffStageRequest:
		var req v1.HandoffStageRequest
		var res v1.HandoffVerifyResponse
		if err := json.Unmarshal(frame.Payload, &req); err != nil {
			res.MismatchDetail = err.Error()
		} else if c.opts.Handlers.HandoffStage == nil {
			res.Project = req.Project
			res.AssignmentVersion = req.AssignmentVersion
			res.MismatchDetail = "handoff stage handler unavailable"
		} else {
			res = c.opts.Handlers.HandoffStage(ctx, req)
		}
		_ = ac.write(ctx, frame.ID, v1.KindHandoffVerifyResponse, res)

	case v1.KindAttachmentTransfer:
		var req v1.AttachmentTransfer
		if err := json.Unmarshal(frame.Payload, &req); err != nil {
			return
		}
		var res v1.AttachmentTransfer
		if c.opts.Handlers.Attachment != nil {
			out, err := c.opts.Handlers.Attachment(ctx, req)
			if err != nil {
				log.Printf("continuum-proxy attachment %s/%s: %v", req.Room, req.Name, err)
				res = v1.AttachmentTransfer{Room: req.Room, Name: req.Name, Direction: req.Direction}
			} else {
				res = out
			}
		} else {
			res = v1.AttachmentTransfer{Room: req.Room, Name: req.Name, Direction: req.Direction}
		}
		_ = ac.write(ctx, frame.ID, v1.KindAttachmentTransfer, res)

	case v1.KindUpdateCommand:
		var cmd v1.UpdateCommand
		var report v1.ProbeReport
		if err := json.Unmarshal(frame.Payload, &cmd); err != nil {
			report = BuildProbeReport(c.opts.Config.Root)
			report.Error = err.Error()
		} else if c.opts.Handlers.Update != nil {
			report = c.opts.Handlers.Update(ctx, cmd)
		} else {
			if err := supervisor.RequestUpdate(c.opts.Config.Root, cmd); err != nil {
				report = BuildProbeReport(c.opts.Config.Root)
				report.Error = err.Error()
			} else {
				report = c.currentProbeReport(cmd.RequiredFunctions)
			}
		}
		_ = ac.write(ctx, frame.ID, v1.KindProbeReport, report)
	}
}

func (c *Client) currentProbeReport(required []string) v1.ProbeReport {
	if saved, raw, ok := readSavedProbeReportRaw(c.opts.Config.Root); ok {
		c.lastSent.Store(raw)
		return saved
	}
	report := BuildProbeReport(c.opts.Config.Root)
	for _, fn := range required {
		if !slices.Contains(report.AvailableFunctions, fn) {
			report.MissingFunctions = append(report.MissingFunctions, fn)
		}
	}
	return report
}

// watchProbeReport pushes updated supervisor probe reports to Main even if no
// reconnect occurred (for example, after an update attempt failed and rolled back).
func (c *Client) watchProbeReport(ctx context.Context) {
	ticker := time.NewTicker(c.opts.ProbePollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			report, raw, ok := readSavedProbeReportRaw(c.opts.Config.Root)
			if !ok {
				continue
			}
			prev, _ := c.lastSent.Load().([]byte)
			if bytes.Equal(prev, raw) {
				continue
			}
			if err := c.SendProbeReport(ctx, report); err == nil {
				c.lastSent.Store(raw)
			}
		}
	}
}

// SendHello sends a fresh Hello frame (call after settings or login changes).
func (c *Client) SendHello(ctx context.Context) error {
	ac := c.currentConn()
	if ac == nil {
		return ErrDisconnected
	}
	return ac.write(ctx, newEnvelopeID(), v1.KindHello, c.buildHello(ctx))
}

// SendProbeReport sends a ProbeReport notification to Main.
func (c *Client) SendProbeReport(ctx context.Context, report v1.ProbeReport) error {
	ac := c.currentConn()
	if ac == nil {
		return ErrDisconnected
	}
	return ac.write(ctx, newEnvelopeID(), v1.KindProbeReport, report)
}

// ErrDisconnected is returned when an outbound call runs without an active WebSocket.
var ErrDisconnected = errors.New("proxy disconnected from Main")

// ForwardCLI sends a CLIForwardRequest over the WebSocket and returns Main's response verbatim.
func (c *Client) ForwardCLI(ctx context.Context, req v1.CLIForwardRequest) (v1.CLIForwardResponse, error) {
	var res v1.CLIForwardResponse
	err := c.sendRPC(ctx, v1.KindCLIForwardRequest, v1.KindCLIForwardResponse, req, &res)
	return res, err
}

// ReadRoom requests scoped room content from Main on behalf of a running session.
func (c *Client) ReadRoom(ctx context.Context, req v1.RoomReadRequest) (v1.RoomReadResponse, error) {
	var res v1.RoomReadResponse
	err := c.sendRPC(ctx, v1.KindRoomReadRequest, v1.KindRoomReadResponse, req, &res)
	return res, err
}

// SendAttachment transfers a named media attachment to Main and waits for its acknowledgement.
func (c *Client) SendAttachment(ctx context.Context, transfer v1.AttachmentTransfer) (v1.AttachmentTransfer, error) {
	var res v1.AttachmentTransfer
	err := c.sendRPC(ctx, v1.KindAttachmentTransfer, v1.KindAttachmentTransfer, transfer, &res)
	return res, err
}

func (c *Client) sendRPC(ctx context.Context, kind, want v1.MessageKind, request, response any) error {
	ac := c.currentConn()
	if ac == nil {
		return ErrDisconnected
	}
	id := newEnvelopeID()
	ch := make(chan v1.Envelope, 1)
	ac.pending.Store(id, ch)
	defer ac.pending.Delete(id)

	rpcCtx, cancel := context.WithTimeout(ctx, c.opts.RPCTimeout)
	defer cancel()
	if err := ac.write(rpcCtx, id, kind, request); err != nil {
		return err
	}
	select {
	case <-rpcCtx.Done():
		return rpcCtx.Err()
	case <-ac.done:
		return ErrDisconnected
	case env := <-ch:
		if env.Kind != want {
			return fmt.Errorf("unexpected %s reply for %s", env.Kind, kind)
		}
		return json.Unmarshal(env.Payload, response)
	}
}

func (c *Client) currentConn() *activeConn {
	c.connMu.RLock()
	defer c.connMu.RUnlock()
	return c.conn
}

func (c *Client) buildHello(ctx context.Context) v1.Hello {
	var rev int64
	if c.opts.Handlers.AppliedRevision != nil {
		rev = c.opts.Handlers.AppliedRevision()
	}
	var logins []v1.ProviderLogin
	if c.opts.Handlers.Logins != nil {
		logins = c.opts.Handlers.Logins(ctx)
	} else {
		logins = ProbeLogins(ctx, c.opts.Config.Root)
	}
	if logins == nil {
		logins = []v1.ProviderLogin{}
	}
	var sessions []v1.SessionRef
	if c.opts.Handlers.ActiveSessions != nil {
		sessions = c.opts.Handlers.ActiveSessions()
	}
	if sessions == nil {
		sessions = []v1.SessionRef{}
	}
	return v1.Hello{
		MachineID:       c.machineID,
		MachineName:     c.opts.Config.MachineName,
		Version:         v1.Version,
		Commit:          c.commit,
		OS:              runtime.GOOS,
		Arch:            runtime.GOARCH,
		AppliedRevision: rev,
		Capabilities:    CapabilitiesFromConfig(c.opts.Config),
		Functions:       ProbeFunctions(),
		Logins:          logins,
		ActiveSessions:  sessions,
	}
}

func (ac *activeConn) write(ctx context.Context, id string, kind v1.MessageKind, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	env := v1.Envelope{
		Version: v1.Version,
		ID:      id,
		Kind:    kind,
		Payload: data,
	}
	ac.writeMu.Lock()
	defer ac.writeMu.Unlock()
	writeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return wsjson.Write(writeCtx, ac.ws, env)
}

func shouldRequestUpdate(currentCommit string, have []string, ack v1.HelloAck) bool {
	if ack.TargetReleaseURL == "" {
		return false
	}
	if ack.TargetCommit != "" && ack.TargetCommit != currentCommit {
		return true
	}
	for _, fn := range ack.RequiredFunctions {
		if !slices.Contains(have, fn) {
			return true
		}
	}
	return false
}

func newEnvelopeID() string {
	return rand.Text()
}
