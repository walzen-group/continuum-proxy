// Command continuum sends argv intact. Main owns parsing, help and permissions.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func main() {
	code, err := forward(context.Background(), os.Args[1:], os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "continuum:", err)
		os.Exit(1)
	}
	os.Exit(code)
}

// Never send session proof to an HTTP proxy, nonlocal listener or redirect.
func bridge(addr string) (*http.Client, string, error) {
	transport := &http.Transport{DisableCompression: true, DisableKeepAlives: true}
	if filepath.IsAbs(addr) {
		addr = "unix://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, "", errors.New("invalid CONTINUUM_URL")
	}
	switch u.Scheme {
	case "unix":
		if u.Host != "" || !filepath.IsAbs(u.Path) {
			return nil, "", errors.New("expected unix:///absolute/path")
		}
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", u.Path)
		}
		addr = "http://localhost"
	case "http", "https":
		if u.Hostname() != "localhost" && !net.ParseIP(u.Hostname()).IsLoopback() {
			return nil, "", errors.New("CONTINUUM_URL must address the local proxy")
		}
	default:
		return nil, "", errors.New("set CONTINUUM_URL to a loopback URL or Unix socket")
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return client, strings.TrimRight(addr, "/") + "/v1/cli", nil
}

func forward(ctx context.Context, args []string, out io.Writer) (int, error) {
	client, endpoint, err := bridge(os.Getenv("CONTINUUM_URL"))
	if err != nil {
		return 1, err
	}
	session := os.Getenv("CONTINUUM_SESSION")
	file := os.Getenv("CONTINUUM_SECRET_FILE")
	if session == "" || file == "" {
		return 1, errors.New("set CONTINUUM_SESSION and CONTINUUM_SECRET_FILE")
	}
	secret, err := os.ReadFile(file)
	if err != nil {
		return 1, err
	}
	if len(bytes.TrimSpace(secret)) == 0 {
		return 1, errors.New("empty session secret")
	}
	body, err := json.Marshal(struct {
		Args []string `json:"args"`
	}{args})
	if err != nil {
		return 1, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(body))
	if err != nil {
		return 1, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Continuum-Session", session)
	req.Header.Set("Continuum-Secret", strings.TrimSpace(string(secret)))
	resp, err := client.Do(req)
	if err != nil {
		return 1, err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(out, resp.Body); err != nil {
		return 1, err
	}
	if status := resp.Header.Get("Continuum-Exit-Code"); status != "" {
		code, err := strconv.ParseUint(status, 10, 8)
		if err != nil {
			return 1, fmt.Errorf("invalid exit code: %w", err)
		}
		return int(code), nil
	}
	if resp.StatusCode/100 != 2 {
		return 1, nil
	}
	return 0, nil
}
