package transport_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/walzen-group/continuum-proxy/internal/buffer"
	"github.com/walzen-group/continuum-proxy/internal/transport"
	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestReconnect_OrderedReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	q, e := buffer.Open(t.TempDir(), "m")
	if e != nil {
		t.Fatal(e)
	}
	for _, p := range []protocol.Payload{protocol.UsageEntry{MachineID: "m", IdempotencyKey: "turn", SubscriptionID: "sub", RecordedAt: time.Now()}, protocol.MeterSnapshot{MachineID: "m", IdempotencyKey: "meter", WindowKind: "day", SubscriptionID: "sub", CapturedAt: time.Now()}} {
		if err := q.Put(p); err != nil {
			t.Fatal(err)
		}
	}
	var attempts atomic.Int32
	var ready, beat atomic.Bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Continuum-Machine-ID") != "m" {
			t.Error("no machine")
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		attempt := attempts.Add(1)
		for i, want := range []protocol.FrameType{protocol.TypeHello, protocol.TypeUsageEntry, protocol.TypeMeterSnapshot, protocol.TypeHeartbeat} {
			_, b, err := conn.Read(ctx)
			if err != nil {
				if ctx.Err() == nil {
					t.Error(err)
				}
				return
			}
			env, p, err := protocol.Decode(b)
			if err != nil || env.Type != want {
				t.Errorf("%d: %s %v", i, b, err)
				return
			}
			var reply protocol.Payload = protocol.Ack{}
			switch v := p.(type) {
			case *protocol.Hello:
				reply = protocol.HelloAck{MachineID: "m", HeartbeatSeconds: 1}
			case *protocol.UsageEntry:
				if v.IdempotencyKey != "turn" {
					t.Error(v)
				}
				if attempt == 1 {
					return
				}
			case *protocol.MeterSnapshot:
				if ready.Load() {
					t.Error("live traffic before replay")
				}
			case *protocol.Heartbeat:
				if v.ActiveSessions != 3 || !ready.Load() {
					t.Error(v)
				}
				beat.Store(true)
				cancel()
				return
			}
			raw, err := protocol.Encode(env.ID, "m", time.Now(), reply)
			if err != nil || conn.Write(ctx, websocket.MessageText, raw) != nil {
				t.Error("reply failed")
				return
			}
		}
	}))
	defer srv.Close()
	c := transport.Client{URL: "wss" + strings.TrimPrefix(srv.URL, "https"), TLS: srv.Client().Transport.(*http.Transport).TLSClientConfig, Buffer: q, Active: func() int { return 3 }, Hello: func(context.Context) protocol.Hello {
		return protocol.Hello{MachineID: "m", Name: "desk", OS: "linux", Arch: "amd64", ProxyVersion: "v"}
	}, Serve: func(ctx context.Context, _ *transport.Peer, _ <-chan transport.Incoming) error {
		ready.Store(true)
		<-ctx.Done()
		return ctx.Err()
	}}
	c.Run(ctx)
	if !beat.Load() || attempts.Load() != 2 {
		t.Fatal("missing reconnect", attempts.Load())
	}
	if _, p, err := q.Head(); err != nil || p != nil {
		t.Fatal(p, err)
	}
}
