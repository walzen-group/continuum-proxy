package transport

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/walzen-group/continuum-proxy/internal/buffer"
	"github.com/walzen-group/continuum-proxy/protocol"
)

type Client struct {
	URL    string
	TLS    *tls.Config
	Hello  func(context.Context) protocol.Hello
	Buffer *buffer.Queue
	Active func() int
	Serve  func(context.Context, *Peer, <-chan Incoming) error
}

type Incoming struct {
	ID   string
	Body protocol.Payload
}

type Peer struct {
	conn    *websocket.Conn
	ctx     context.Context
	machine string
	mu      sync.Mutex
	pending map[string]chan protocol.Payload
}

func (p *Peer) Send(ctx context.Context, id string, body protocol.Payload) error {
	if id == "" {
		id = rand.Text()
	}
	b, err := protocol.Encode(id, p.machine, time.Now().UTC(), body)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return p.conn.Write(ctx, websocket.MessageText, b)
}

func (p *Peer) Call(ctx context.Context, body protocol.Payload) (protocol.Payload, error) {
	var reply protocol.Payload
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := p.Exchange(ctx, body, nil, func(msg protocol.Payload) (bool, error) { reply = msg; return false, nil })
	return reply, err
}

func (p *Peer) Exchange(ctx context.Context, body protocol.Payload, upload func(func(protocol.Payload) error) error, consume func(protocol.Payload) (bool, error)) error {
	id := rand.Text()
	replies := make(chan protocol.Payload, 32)
	p.mu.Lock()
	p.pending[id] = replies
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.pending, id); p.mu.Unlock() }()
	send := func(v protocol.Payload) error { return p.Send(ctx, id, v) }
	if err := send(body); err != nil {
		return err
	}
	if upload != nil {
		if err := upload(send); err != nil {
			return err
		}
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.ctx.Done():
			return p.ctx.Err()
		case v := <-replies:
			if e, ok := v.(*protocol.Error); ok {
				return e
			}
			more, err := consume(v)
			if err != nil || !more {
				return err
			}
		}
	}
}

func (p *Peer) read(in chan<- Incoming) error {
	for {
		_, b, err := p.conn.Read(p.ctx)
		if err != nil {
			return err
		}
		e, v, err := protocol.Decode(b)
		if err != nil {
			return err
		}
		if e.MachineID != p.machine {
			return errors.New("unexpected machine ID")
		}
		p.mu.Lock()
		ch := p.pending[e.ID]
		p.mu.Unlock()
		if ch != nil {
			select {
			case ch <- v:
			case <-p.ctx.Done():
				return p.ctx.Err()
			case <-time.After(30 * time.Second):
				return errors.New("stalled reply stream")
			}
			continue
		}
		switch v.(type) {
		case *protocol.Ack, *protocol.HTTPResponse:
			continue
		case *protocol.Error:
			log.Print(v)
			continue
		}
		select {
		case in <- Incoming{e.ID, v}:
		case <-p.ctx.Done():
			return p.ctx.Err()
		case <-time.After(30 * time.Second):
			return errors.New("stalled request stream")
		}
	}
}

func (p *Peer) acknowledged(ctx context.Context, v protocol.Payload) error {
	reply, err := p.Call(ctx, v)
	if err != nil {
		return err
	}
	if _, ok := reply.(*protocol.Ack); !ok {
		return fmt.Errorf("expected ack for %s", v.FrameType())
	}
	return nil
}

func (c *Client) drain(ctx context.Context, p *Peer) error {
	for {
		file, v, err := c.Buffer.Head()
		if err != nil || v == nil {
			return err
		}
		if err := p.acknowledged(ctx, v); err != nil {
			return err
		}
		if err := c.Buffer.Ack(file); err != nil {
			return err
		}
	}
}

func (c *Client) connect(parent context.Context, ready func()) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	hello := c.Hello(ctx)
	tlsConfig := c.TLS.Clone()
	tlsConfig.MinVersion = tls.VersionTLS13
	headers := http.Header{}
	headers.Set("X-Continuum-Machine-ID", hello.MachineID)
	dial, stop := context.WithTimeout(ctx, 20*time.Second)
	conn, _, err := websocket.Dial(dial, c.URL, &websocket.DialOptions{HTTPHeader: headers, HTTPClient: &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig}}})
	stop()
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(32 << 20)
	p := &Peer{conn: conn, ctx: ctx, machine: hello.MachineID, pending: make(map[string]chan protocol.Payload)}
	in := make(chan Incoming, 128)
	var workers sync.WaitGroup
	run := func(f func() error) { workers.Add(1); go func() { defer workers.Done(); cancel(f()) }() }
	defer func() { cancel(nil); workers.Wait() }()
	run(func() error { return p.read(in) })
	reply, err := p.Call(ctx, hello)
	if err != nil {
		return err
	}
	ack, ok := reply.(*protocol.HelloAck)
	if !ok {
		return errors.New("expected hello_ack")
	}
	interval := time.Duration(ack.HeartbeatSeconds) * time.Second
	if interval <= 0 {
		interval = 15 * time.Second
	}
	run(func() error {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
				h := protocol.Heartbeat{}
				if c.Active != nil {
					h.ActiveSessions = c.Active()
				}
				if err := p.acknowledged(ctx, h); err != nil {
					return err
				}
			}
		}
	})
	if err := c.drain(ctx, p); err != nil {
		return err
	}
	ready()
	run(func() error { return c.Serve(ctx, p, in) })
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-c.Buffer.Changed():
			if err := c.drain(ctx, p); err != nil {
				return err
			}
		}
	}
}

func (c *Client) Run(ctx context.Context) error {
	delay := time.Second
	for ctx.Err() == nil {
		err := c.connect(ctx, func() { delay = time.Second })
		if ctx.Err() != nil {
			break
		}
		log.Printf("proxy connection: %v; retry in %s", err, delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(1*time.Minute, 2*delay)
	}
	return ctx.Err()
}
