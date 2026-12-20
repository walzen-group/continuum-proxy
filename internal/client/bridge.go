package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

const (
	sessionHeader = "Continuum-Session"
	secretHeader  = "Continuum-Secret"
	maxBridgeBody = 16 << 20
)

// CLIForwarder sends CLI forward requests over the mTLS WebSocket link.
type CLIForwarder interface {
	ForwardCLI(context.Context, v1.CLIForwardRequest) (v1.CLIForwardResponse, error)
}

// Bridge exposes a local Unix socket or loopback HTTP server for cmd/continuum.
type Bridge struct {
	forwarder CLIForwarder
	server    *http.Server
	listener  net.Listener
	addr      string
	unixPath  string
}

// NewBridge binds a local listener (unix:///abs/path, /abs/path, or http://127.0.0.1:port)
// without starting the accept loop yet.
func NewBridge(listen string, forwarder CLIForwarder) (*Bridge, error) {
	if forwarder == nil {
		return nil, errors.New("CLI forwarder is required")
	}
	network, target, publicAddr, unixPath, err := parseBridgeListen(listen)
	if err != nil {
		return nil, err
	}
	if unixPath != "" {
		if err := os.MkdirAll(filepath.Dir(unixPath), 0o700); err != nil {
			return nil, err
		}
		if info, err := os.Lstat(unixPath); err == nil {
			if info.Mode()&os.ModeSocket == 0 {
				return nil, fmt.Errorf("refusing to remove non-socket path %q", unixPath)
			}
			if err := os.Remove(unixPath); err != nil {
				return nil, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	ln, err := net.Listen(network, target)
	if err != nil {
		return nil, err
	}
	if unixPath != "" {
		if err := os.Chmod(unixPath, 0o600); err != nil {
			ln.Close()
			os.Remove(unixPath)
			return nil, err
		}
		publicAddr = "unix://" + unixPath
	} else {
		publicAddr = "http://" + ln.Addr().String()
	}
	b := &Bridge{
		forwarder: forwarder,
		listener:  ln,
		addr:      publicAddr,
		unixPath:  unixPath,
	}
	b.server = &http.Server{
		Handler:           b.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       time.Minute,
	}
	return b, nil
}

// URL returns the CONTINUUM_URL value clients should use to reach this bridge.
func (b *Bridge) URL() string { return b.addr }

// Serve runs the local bridge until ctx is cancelled or the listener fails.
func (b *Bridge) Serve(ctx context.Context) error {
	done := make(chan error, 1)
	go func() {
		err := b.server.Serve(b.listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		done <- err
	}()
	select {
	case err := <-done:
		b.cleanupUnix()
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = b.server.Shutdown(shutdownCtx)
		b.cleanupUnix()
		return <-done
	}
}

func (b *Bridge) cleanupUnix() {
	if b.unixPath != "" {
		_ = os.Remove(b.unixPath)
	}
}

// Handler returns the HTTP handler that tunnels /v1/cli and /v1/* calls over WebSocket.
func (b *Bridge) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if len(r.Header.Values(sessionHeader)) != 1 || strings.TrimSpace(r.Header.Get(sessionHeader)) == "" ||
			len(r.Header.Values(secretHeader)) != 1 || strings.TrimSpace(r.Header.Get(secretHeader)) == "" {
			http.Error(w, "session credentials required", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBridgeBody)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		headers := make(map[string][]string, len(r.Header))
		for k, vals := range r.Header {
			headers[k] = append([]string(nil), vals...)
		}
		res, err := b.forwarder.ForwardCLI(r.Context(), v1.CLIForwardRequest{
			Method:  r.Method,
			Path:    r.URL.Path,
			Query:   r.URL.RawQuery,
			Headers: headers,
			Body:    body,
		})
		if err != nil {
			if errors.Is(err, ErrDisconnected) {
				http.Error(w, "proxy disconnected from Main", http.StatusServiceUnavailable)
				return
			}
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		for k, vals := range res.Headers {
			switch strings.ToLower(k) {
			case "content-length", "transfer-encoding", "connection":
				continue
			}
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		status := res.Status
		if status <= 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		_, _ = w.Write(res.Body)
	})
}

func parseBridgeListen(listen string) (network, target, publicAddr, unixPath string, err error) {
	if listen == "" {
		return "tcp", "127.0.0.1:0", "", "", nil
	}
	if filepath.IsAbs(listen) {
		listen = "unix://" + listen
	}
	u, err := url.Parse(listen)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", "", "", "", fmt.Errorf("invalid bridge listen address %q", listen)
	}
	switch u.Scheme {
	case "unix":
		if u.Host != "" || !filepath.IsAbs(u.Path) {
			return "", "", "", "", fmt.Errorf("expected unix:///absolute/path, got %q", listen)
		}
		return "unix", u.Path, "unix://" + u.Path, u.Path, nil
	case "http":
		host := u.Hostname()
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return "", "", "", "", fmt.Errorf("bridge must listen on loopback, got %q", listen)
		}
		port := u.Port()
		if port == "" {
			port = "0"
		}
		return "tcp", net.JoinHostPort(host, port), listen, "", nil
	default:
		return "", "", "", "", fmt.Errorf("unsupported bridge listen scheme in %q (use unix:// or http://127.0.0.1:...)", listen)
	}
}
