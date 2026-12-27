package tunnel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/walzen-group/continuum-proxy/protocol"
)

type Exchange interface {
	Exchange(context.Context, protocol.Payload, func(func(protocol.Payload) error) error, func(protocol.Payload) (bool, error)) error
}

type Bridge struct {
	API, Exchanger string
	servers        []*http.Server
	mu             sync.RWMutex
	peer           Exchange
}

func Listen() (*Bridge, error) {
	b := new(Bridge)
	for _, target := range []protocol.HTTPTarget{protocol.TargetAPI, protocol.TargetExchanger} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			b.Close()
			return nil, err
		}
		origin := "http://" + ln.Addr().String()
		if target == protocol.TargetAPI {
			b.API = origin
		} else {
			b.Exchanger = origin
		}
		s := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b.forward(target, w, r) })}
		b.servers = append(b.servers, s)
		go s.Serve(ln)
	}
	return b, nil
}

func (b *Bridge) Close() {
	for _, s := range b.servers {
		s.Close()
	}
}
func (b *Bridge) Attach(peer Exchange) { b.mu.Lock(); b.peer = peer; b.mu.Unlock() }

func headers(h http.Header) http.Header {
	out := h.Clone()
	if out == nil {
		out = http.Header{}
	}
	for _, v := range strings.Split(h.Get("Connection"), ",") {
		out.Del(strings.TrimSpace(v))
	}
	for _, k := range []string{"Connection", "Keep-Alive", "Transfer-Encoding", "Upgrade", "Proxy-Connection", "Trailer", "Content-Length"} {
		out.Del(k)
	}
	return out
}

const block = 64 << 10

func chunks(r io.Reader, send func(protocol.Payload) error) error {
	buf := make([]byte, block)
	for {
		n, err := r.Read(buf)
		if err != nil && err != io.EOF {
			return err
		}
		if n > 0 || err == io.EOF {
			if e := send(protocol.HTTPChunk{Body: buf[:n], More: err == nil}); e != nil {
				return e
			}
		}
		if err == io.EOF {
			return nil
		}
	}
}

func (b *Bridge) forward(target protocol.HTTPTarget, w http.ResponseWriter, r *http.Request) {
	b.mu.RLock()
	peer := b.peer
	b.mu.RUnlock()
	if peer == nil {
		http.Error(w, "Main offline", http.StatusServiceUnavailable)
		return
	}
	req := protocol.HTTPRequest{Target: target, Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, Headers: headers(r.Header)}
	var upload func(func(protocol.Payload) error) error
	if r.ContentLength < 0 || r.ContentLength > block {
		req.More = true
		upload = func(send func(protocol.Payload) error) error { return chunks(r.Body, send) }
	} else {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		req.Body = data
	}
	started := false
	err := peer.Exchange(r.Context(), req, upload, func(v protocol.Payload) (bool, error) {
		var data []byte
		var more bool
		switch msg := v.(type) {
		case *protocol.HTTPResponse:
			if started {
				return false, errors.New("duplicate HTTP response")
			}
			for k, values := range headers(msg.Headers) {
				w.Header()[k] = values
			}
			w.WriteHeader(msg.StatusCode)
			started = true
			data, more = msg.Body, msg.More
		case *protocol.HTTPChunk:
			if !started {
				return false, errors.New("chunk before response")
			}
			data, more = msg.Body, msg.More
		default:
			return false, errors.New("unexpected HTTP reply")
		}
		_, err := w.Write(data)
		if more && err == nil {
			err = http.NewResponseController(w).Flush()
		}
		return more, err
	})
	if err != nil && !started {
		http.Error(w, err.Error(), http.StatusBadGateway)
	}
}

type Modules []protocol.ModuleManifest

func (m Modules) Serve(ctx context.Context, r protocol.HTTPRequest, send func(protocol.Payload) error) error {
	for _, mod := range m {
		if r.Target == protocol.TargetModule && mod.Name == r.Module {
			return serve(ctx, mod, r, send)
		}
	}
	return fmt.Errorf("unknown proxy module %q", r.Module)
}

func serve(ctx context.Context, mod protocol.ModuleManifest, r protocol.HTTPRequest, send func(protocol.Payload) error) error {
	base := strings.TrimRight(mod.ServiceURL, "/")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if mod.SocketPath != "" {
		base = "http://localhost"
		client.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", mod.SocketPath)
		}}
		defer client.CloseIdleConnections()
	}
	if r.Path == "/openapi.json" && mod.OpenAPIPath != "" {
		r.Path = "/" + strings.TrimLeft(mod.OpenAPIPath, "/")
	}
	u, err := url.Parse(base + r.Path)
	if err != nil {
		return err
	}
	u.RawQuery = r.Query
	req, err := http.NewRequestWithContext(ctx, r.Method, u.String(), bytes.NewReader(r.Body))
	if err != nil {
		return err
	}
	req.Header = headers(r.Headers)
	if mod.AuthKeyFile != "" {
		key, err := os.ReadFile(mod.AuthKeyFile)
		if err != nil {
			return err
		}
		req.Header.Set(mod.AuthHeader, strings.TrimSpace(string(key)))
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	out := protocol.HTTPResponse{StatusCode: resp.StatusCode, Headers: headers(resp.Header), More: resp.ContentLength < 0 || resp.ContentLength > block}
	if !out.More {
		out.Body, err = io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
	}
	if err := send(out); err != nil || !out.More {
		return err
	}
	return chunks(resp.Body, send)
}
