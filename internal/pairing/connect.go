// Package pairing implements self-service Walzen pairing for continuum-proxy.
// Private keys are generated locally and never leave <root>/state/proxy/.
package pairing

import (
	"bufio"
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/walzen-group/continuum-proxy/internal/config"
	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

const (
	ModeBrowser  = "browser"
	ModeHeadless = "headless"

	defaultPollInterval = 2 * time.Second
	maxResponseBytes    = 1 << 20
)

var (
	ErrCodeInvalid = errors.New("pairing code is invalid, already used, or cancelled")
	ErrExpired     = errors.New("pairing request expired")
	ErrCancelled   = errors.New("pairing cancelled")
)

// Identity stores pairing metadata outside proxy.toml so config.Load stays strict.
type Identity struct {
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`
	DaemonURL   string `json:"daemon_url"`
}

// Options configures a single continuum-proxy connect invocation.
type Options struct {
	Root         string
	DaemonURL    string
	MachineName  string
	Headless     bool
	Code         string
	KeyType      string // "ed25519" (default) or "ecdsa"
	Force        bool
	PollInterval time.Duration
	MaxRetries   int
	Client       *http.Client
	Now          func() time.Time
	Out          io.Writer
	In           io.Reader
	OpenBrowser  func(string) error
	// OnRetry lets callers supply a corrected code, request a fresh code (empty string),
	// or return ErrCancelled to abort when headless pairing rejects a code or expires.
	OnRetry func(ctx context.Context, cause error) (newCode string, err error)
}

// Result describes the persisted pairing outputs.
type Result struct {
	MachineID   string
	MachineName string
	DaemonURL   string
	ConfigPath  string
	CertPath    string
	KeyPath     string
	CAPath      string
	Code        string
	BrowserURL  string
}

// StateDir returns <root>/state/proxy.
func StateDir(root string) string {
	return filepath.Join(root, "state", "proxy")
}

// LoadIdentity reads machine identity from <root>/state/proxy/identity.json.
func LoadIdentity(root string) (Identity, error) {
	var id Identity
	data, err := os.ReadFile(filepath.Join(StateDir(root), "identity.json"))
	if err != nil {
		return id, err
	}
	if err := json.Unmarshal(data, &id); err != nil {
		return id, fmt.Errorf("invalid identity.json: %w", err)
	}
	return id, nil
}

// Connect runs the browser or headless Walzen pairing flow without admin approval.
func Connect(ctx context.Context, opts Options) (Result, error) {
	var res Result
	root, err := validateRoot(opts.Root)
	if err != nil {
		return res, err
	}
	name := strings.TrimSpace(opts.MachineName)
	if name == "" || len(name) > 128 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return res, errors.New("machine name must be 1-128 printable characters")
	}
	baseURL, err := validateDaemonURL(opts.DaemonURL, opts.Client != nil)
	if err != nil {
		return res, err
	}
	stateDir := StateDir(root)
	certPath := filepath.Join(stateDir, "client.crt")
	if !opts.Force {
		if _, err := os.Stat(certPath); err == nil {
			return res, fmt.Errorf("already paired (%s exists); pass --force to replace credentials", certPath)
		} else if !errors.Is(err, os.ErrNotExist) {
			return res, err
		}
	}
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultPollInterval
	}
	httpClient := opts.Client
	if httpClient == nil {
		httpClient = defaultTLSClient()
	}
	openBrowser := opts.OpenBrowser
	if openBrowser == nil {
		openBrowser = defaultOpenBrowser
	}

	keyPath, csrPEM, privKey, err := generateAndWriteKeyCSR(stateDir, name, opts.KeyType)
	if err != nil {
		return res, err
	}

	mode := ModeBrowser
	if opts.Headless {
		mode = ModeHeadless
	}

	code := strings.TrimSpace(opts.Code)
	var browserURL string
	var expiresAt time.Time

	retryHandler := opts.OnRetry
	if retryHandler == nil && opts.Headless && opts.In != nil {
		reader := bufio.NewReader(opts.In)
		retryHandler = func(_ context.Context, cause error) (string, error) {
			fmt.Fprintf(out, "Pairing failed: %v\n", cause)
			fmt.Fprint(out, "Enter a new code, 'new' to request a fresh code, or 'cancel' to abort: ")
			line, readErr := reader.ReadString('\n')
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				return "", readErr
			}
			line = strings.TrimSpace(line)
			switch strings.ToLower(line) {
			case "", "cancel", "q", "quit":
				return "", ErrCancelled
			case "new":
				return "", nil
			default:
				return line, nil
			}
		}
	}

	maxAttempts := opts.MaxRetries + 1
	if maxAttempts < 1 {
		maxAttempts = 1
	}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return res, ErrCancelled
		}
		if code == "" {
			started, err := startPairing(ctx, httpClient, baseURL, mode, name)
			if err != nil {
				return res, err
			}
			code = strings.TrimSpace(started.Code)
			browserURL = started.BrowserURL
			expiresAt = started.ExpiresAt
			if mode == ModeHeadless {
				fmt.Fprintf(out, "Headless pairing code for %q: %s\n", name, code)
				if browserURL != "" {
					fmt.Fprintf(out, "Enter or confirm on another device at: %s\n", browserURL)
				}
				if !expiresAt.IsZero() {
					fmt.Fprintf(out, "Code expires at: %s\n", expiresAt.UTC().Format(time.RFC3339))
				}
			} else {
				fmt.Fprintf(out, "Confirm pairing for %q (%s) in Walzen: %s\n", name, code, browserURL)
				if browserURL != "" {
					if err := openBrowser(browserURL); err != nil {
						fmt.Fprintf(out, "Could not open browser automatically (%v); open the URL above manually.\n", err)
					}
				}
			}
		}

		// Send the first /pair/complete immediately to bind our CSR to the code
		// before the user confirms it in Walzen.
		paired, err := pollComplete(ctx, httpClient, baseURL, code, csrPEM, expiresAt, pollInterval, nowFn)
		if err == nil {
			return persistPairing(root, stateDir, keyPath, baseURL, name, code, browserURL, privKey, paired)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, ErrCancelled) {
			return res, ErrCancelled
		}
		if mode != ModeHeadless || retryHandler == nil || attempt+1 >= maxAttempts {
			return res, err
		}
		if !errors.Is(err, ErrCodeInvalid) && !errors.Is(err, ErrExpired) {
			return res, err
		}
		nextCode, retryErr := retryHandler(ctx, err)
		if retryErr != nil {
			return res, retryErr
		}
		code = strings.TrimSpace(nextCode)
		browserURL = ""
		expiresAt = time.Time{}
	}
	return res, ErrCodeInvalid
}

// GenerateKeyAndCSR creates a local Ed25519 (default) or P-256 ECDSA keypair
// and PEM CSR under dir, storing both with mode 0600.
func GenerateKeyAndCSR(dir, machineName, keyType string) (keyPath, csrPEM string, err error) {
	keyPath, csrPEM, _, err = generateAndWriteKeyCSR(dir, machineName, keyType)
	return keyPath, csrPEM, err
}

func generateAndWriteKeyCSR(dir, machineName, keyType string) (string, string, crypto.Signer, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", nil, err
	}
	var priv crypto.Signer
	var err error
	switch strings.ToLower(strings.TrimSpace(keyType)) {
	case "", "ed25519":
		_, priv, err = ed25519.GenerateKey(rand.Reader)
	case "ecdsa", "p256":
		priv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	default:
		return "", "", nil, fmt.Errorf("unsupported key type %q (use ed25519 or ecdsa)", keyType)
	}
	if err != nil {
		return "", "", nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return "", "", nil, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: machineName},
	}, priv)
	if err != nil {
		return "", "", nil, err
	}
	csrPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER})

	keyPath := filepath.Join(dir, "client.key")
	csrPath := filepath.Join(dir, "client.csr")
	if err := writeAtomic(keyPath, keyPEM, 0o600); err != nil {
		return "", "", nil, err
	}
	if err := writeAtomic(csrPath, csrPEM, 0o600); err != nil {
		return "", "", nil, err
	}
	return keyPath, string(csrPEM), priv, nil
}

func startPairing(ctx context.Context, client *http.Client, baseURL, mode, machineName string) (v1.StartPairingResponse, error) {
	var out v1.StartPairingResponse
	body, err := json.Marshal(v1.StartPairingRequest{MachineName: machineName})
	if err != nil {
		return out, err
	}
	endpoint := baseURL + "/pair/start?mode=" + url.QueryEscape(mode)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return out, fmt.Errorf("pairing start: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return out, err
	}
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("pairing start returned %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, fmt.Errorf("decode pairing start response: %w", err)
	}
	if strings.TrimSpace(out.Code) == "" {
		return out, errors.New("pairing start returned empty code")
	}
	return out, nil
}

func pollComplete(ctx context.Context, client *http.Client, baseURL, code, csrPEM string, expiresAt time.Time, interval time.Duration, nowFn func() time.Time) (v1.CompletePairingResponse, error) {
	var out v1.CompletePairingResponse
	payload, err := json.Marshal(v1.CompletePairingRequest{Code: code, CSR: csrPEM})
	if err != nil {
		return out, err
	}
	endpoint := baseURL + "/pair/complete"
	for {
		if ctx.Err() != nil {
			return out, ErrCancelled
		}
		if !expiresAt.IsZero() && !nowFn().Before(expiresAt) {
			return out, ErrExpired
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return out, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return out, ErrCancelled
			}
			return out, fmt.Errorf("pairing complete: %w", err)
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		resp.Body.Close()
		if readErr != nil {
			return out, readErr
		}
		switch resp.StatusCode {
		case http.StatusOK:
			if err := json.Unmarshal(data, &out); err != nil {
				return out, fmt.Errorf("decode pairing response: %w", err)
			}
			if out.MachineID == "" || out.ClientCertPEM == "" || out.CACertPEM == "" {
				return out, errors.New("pairing response missing machine_id or certificate PEM")
			}
			return out, nil
		case http.StatusAccepted:
			wait := interval
			if !expiresAt.IsZero() {
				rem := expiresAt.Sub(nowFn())
				if rem <= 0 {
					return out, ErrExpired
				}
				if rem < wait {
					wait = rem
				}
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return out, ErrCancelled
			case <-timer.C:
			}
		case http.StatusGone:
			return out, ErrCodeInvalid
		case http.StatusBadRequest:
			return out, fmt.Errorf("pairing rejected: %s", strings.TrimSpace(string(data)))
		default:
			return out, fmt.Errorf("pairing complete returned %s: %s", resp.Status, strings.TrimSpace(string(data)))
		}
	}
}

func persistPairing(root, stateDir, keyPath, fallbackURL, name, code, browserURL string, priv crypto.Signer, paired v1.CompletePairingResponse) (Result, error) {
	var res Result
	if err := verifyIssuedCert(paired.ClientCertPEM, paired.CACertPEM, priv); err != nil {
		return res, err
	}
	daemonURL := strings.TrimRight(strings.TrimSpace(paired.DaemonURL), "/")
	if daemonURL == "" {
		daemonURL = fallbackURL
	}
	certPath := filepath.Join(stateDir, "client.crt")
	caPath := filepath.Join(stateDir, "ca.crt")
	idPath := filepath.Join(stateDir, "identity.json")
	cfgPath := filepath.Join(root, "proxy.toml")

	if err := writeAtomic(certPath, []byte(paired.ClientCertPEM), 0o600); err != nil {
		return res, err
	}
	if err := writeAtomic(caPath, []byte(paired.CACertPEM), 0o644); err != nil {
		return res, err
	}
	idBytes, err := json.MarshalIndent(Identity{
		MachineID:   paired.MachineID,
		MachineName: name,
		DaemonURL:   daemonURL,
	}, "", "  ")
	if err != nil {
		return res, err
	}
	if err := writeAtomic(idPath, append(idBytes, '\n'), 0o600); err != nil {
		return res, err
	}

	var cfg config.Config
	if existing, err := config.Load(cfgPath); err == nil {
		cfg = *existing
	} else if !errors.Is(err, os.ErrNotExist) {
		return res, fmt.Errorf("load existing proxy.toml: %w", err)
	}
	cfg.Root = root
	cfg.MachineName = name
	cfg.DaemonURL = daemonURL
	cfg.MTLS = config.MTLS{
		CertFile: filepath.ToSlash(filepath.Join("state", "proxy", "client.crt")),
		KeyFile:  filepath.ToSlash(filepath.Join("state", "proxy", "client.key")),
		CAFile:   filepath.ToSlash(filepath.Join("state", "proxy", "ca.crt")),
	}
	if err := config.Save(cfgPath, &cfg); err != nil {
		return res, err
	}
	return Result{
		MachineID:   paired.MachineID,
		MachineName: name,
		DaemonURL:   daemonURL,
		ConfigPath:  cfgPath,
		CertPath:    certPath,
		KeyPath:     keyPath,
		CAPath:      caPath,
		Code:        code,
		BrowserURL:  browserURL,
	}, nil
}

func verifyIssuedCert(clientPEM, caPEM string, priv crypto.Signer) error {
	cBlock, _ := pem.Decode([]byte(clientPEM))
	if cBlock == nil || cBlock.Type != "CERTIFICATE" {
		return errors.New("invalid client certificate PEM")
	}
	leaf, err := x509.ParseCertificate(cBlock.Bytes)
	if err != nil {
		return fmt.Errorf("parse client certificate: %w", err)
	}
	if pub, ok := leaf.PublicKey.(interface{ Equal(crypto.PublicKey) bool }); !ok || !pub.Equal(priv.Public()) {
		return errors.New("issued client certificate does not match local private key")
	}
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM([]byte(caPEM)) {
		return errors.New("invalid CA certificate PEM")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots:     caPool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		return fmt.Errorf("verify issued client certificate against CA: %w", err)
	}
	return nil
}

func validateRoot(root string) (string, error) {
	if root == "" {
		return "", errors.New("proxy root is required")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func validateDaemonURL(raw string, allowLoopbackHTTP bool) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid daemon URL %q", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		ip := net.ParseIP(u.Hostname())
		if !allowLoopbackHTTP || (u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback())) {
			return "", fmt.Errorf("daemon URL must use https: %q", raw)
		}
	default:
		return "", fmt.Errorf("daemon URL must use https: %q", raw)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func defaultTLSClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func defaultOpenBrowser(target string) error {
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("refusing to open non-HTTP URL %q", target)
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", target)
	case "linux":
		cmd = exec.Command("xdg-open", target)
	default:
		return fmt.Errorf("automatic browser open unsupported on %s", runtime.GOOS)
	}
	return cmd.Start()
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
