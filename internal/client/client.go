package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/buffer"
	"github.com/walzen-group/continuum-proxy/internal/harnesses"
	"github.com/walzen-group/continuum-proxy/internal/interactive"
	"github.com/walzen-group/continuum-proxy/internal/pairing"
	"github.com/walzen-group/continuum-proxy/internal/runner"
	"github.com/walzen-group/continuum-proxy/internal/session"
	"github.com/walzen-group/continuum-proxy/internal/store"
	"github.com/walzen-group/continuum-proxy/internal/transport"
	"github.com/walzen-group/continuum-proxy/internal/tunnel"
	"github.com/walzen-group/continuum-proxy/protocol"
)

type Client struct {
	Config   Config
	Identity pairing.Identity
	Version  string
	Terminal *interactive.Options
}

type connection struct {
	*Client
	runner *runner.Runner
	peer   *transport.Peer
}

func (c *Client) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cfg := c.Config
	q, err := buffer.Open(cfg.Root, c.Identity.MachineID)
	if err != nil {
		return err
	}
	bridge, err := tunnel.Listen()
	if err != nil {
		return err
	}
	defer bridge.Close()
	manager := &harnesses.Manager{Root: cfg.Root, Sources: cfg.Harnesses}
	bindings := session.Bindings{API: bridge.API, Exchanger: bridge.Exchanger}
	ledger := session.Ledger{Queue: q, Accounts: cfg.Accounts, Machine: c.Identity.MachineID}
	var current atomic.Pointer[runner.Runner]
	var register protocol.SessionEvent
	if c.Terminal != nil {
		register, err = c.Terminal.Register()
		if err != nil {
			return err
		}
	}
	var terminalPeer atomic.Pointer[transport.Peer]
	var terminalDone chan error
	var terminalCancel context.CancelFunc
	tc := transport.Client{URL: c.Identity.URL, TLS: c.Identity.TLS, Buffer: q, Hello: func(ctx context.Context) protocol.Hello { return cfg.Hello(ctx, c.Identity, c.Version, manager) }, Active: func() int {
		if c.Terminal != nil {
			return 1
		}
		if running := current.Load(); running != nil {
			return running.Active()
		}
		return 0
	}}
	tc.Serve = func(link context.Context, peer *transport.Peer, in <-chan transport.Incoming) error {
		r := &runner.Runner{Root: cfg.Root, Path: cfg.Paseo, Runtime: cfg.Runtime, Harnesses: manager, Bindings: bindings, Ledger: ledger, Emit: func(e protocol.SessionEvent) error { return peer.Send(link, "", e) }}
		current.Store(r)
		defer current.Store(nil)
		bridge.Attach(peer)
		defer bridge.Attach(nil)
		if c.Terminal != nil {
			register.Timestamp = time.Now().UTC()
			reply, e := peer.Call(link, register)
			if e != nil {
				if link.Err() == nil {
					err = e
					cancel()
				}
				return e
			}
			launch, ok := reply.(*protocol.SessionLaunch)
			if !ok || launch.SessionID != register.SessionID || launch.Mode != protocol.ModeInteractive || launch.Harness != register.Harness {
				err = errors.New("unexpected terminal registration reply")
				cancel()
				return err
			}
			terminalPeer.Store(peer)
			defer terminalPeer.Store(nil)
			if terminalDone == nil {
				plan, e := interactive.Prepare(link, manager, bindings, *launch, c.Terminal.Args)
				if e != nil {
					err = e
					cancel()
					return e
				}
				terminalDone = make(chan error, 1)
				var run context.Context
				run, terminalCancel = context.WithCancel(ctx)
				unregister := register
				unregister.Kind = protocol.EventInteractiveUnregister
				unregister.Seq++
				go func() {
					result := plan.Run(run, ledger)
					deadline := time.Now().Add(5 * time.Second)
					for time.Now().Before(deadline) && ctx.Err() == nil {
						_, p, e := q.Head()
						if p == nil || e != nil {
							break
						}
						time.Sleep(20 * time.Millisecond)
					}
					if active := terminalPeer.Load(); active != nil {
						unregister.Timestamp = time.Now().UTC()
						end, stop := context.WithTimeout(ctx, time.Second)
						result = errors.Join(result, active.Send(end, "", unregister))
						stop()
					}
					terminalDone <- result
					cancel()
				}()
			}
		}
		conn := connection{Client: c, peer: peer, runner: r}
		return conn.serve(link, in, register.SessionID, terminalCancel)
	}
	runErr := tc.Run(ctx)
	if terminalDone != nil {
		terminalCancel()
		return errors.Join(err, <-terminalDone)
	}
	if err != nil {
		return err
	}
	return runErr
}

func (c connection) serve(ctx context.Context, in <-chan transport.Incoming, terminal string, stop context.CancelFunc) error {
	var wg sync.WaitGroup
	defer c.runner.Close()
	defer wg.Wait()
	uploads := make(map[string]*protocol.HTTPRequest)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case request := <-in:
			switch v := request.Body.(type) {
			case *protocol.HTTPRequest:
				if v.More {
					uploads[request.ID] = v
					continue
				}
			case *protocol.HTTPChunk:
				head := uploads[request.ID]
				if head == nil {
					continue
				}
				head.Body = append(head.Body, v.Body...)
				if v.More {
					continue
				}
				delete(uploads, request.ID)
				head.More = false
				request.Body = head
			case *protocol.SessionStop:
				if stop != nil && v.SessionID == terminal {
					if err := c.peer.Send(ctx, request.ID, protocol.Ack{}); err != nil {
						return err
					}
					stop()
					continue
				}
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				send := func(v protocol.Payload) error { return c.peer.Send(ctx, request.ID, v) }
				if err := c.handle(ctx, request.Body, send); err != nil && ctx.Err() == nil {
					if e := send(protocol.Error{Code: "proxy_error", Message: err.Error()}); e != nil {
						log.Print(e)
					}
				}
			}()
		}
	}
}

func (c connection) handle(ctx context.Context, v protocol.Payload, send func(protocol.Payload) error) error {
	switch msg := v.(type) {
	case *protocol.HTTPRequest:
		return tunnel.Modules(c.Config.Modules).Serve(ctx, *msg, send)
	case *protocol.Control:
		switch msg.Kind {
		case protocol.ControlProbeRequest:
			report := c.Config.Probe(c.Version)
			return send(protocol.Control{Kind: protocol.ControlProbeReport, Report: &report})
		case protocol.ControlUpdateAvailable:
			b, err := json.Marshal(msg.Update)
			if err != nil {
				return err
			}
			if err := store.Write(filepath.Join(c.Config.Root, "state", "update-available.json"), b); err != nil {
				return err
			}
			return send(protocol.Ack{})
		default:
			return fmt.Errorf("unexpected control %s", msg.Kind)
		}
	case *protocol.Heartbeat:
		return send(protocol.Ack{})
	default:
		result, err := c.runner.Handle(ctx, v)
		if err != nil {
			return err
		}
		return send(result)
	}
}
