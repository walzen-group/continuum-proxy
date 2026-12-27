package runner

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/harnesses"
	"github.com/walzen-group/continuum-proxy/internal/sandbox"
	"github.com/walzen-group/continuum-proxy/internal/session"
	"github.com/walzen-group/continuum-proxy/protocol"
)

type Runner struct {
	Root, Path string
	Runtime    []string
	Harnesses  *harnesses.Manager
	Bindings   session.Bindings
	Ledger     session.Ledger
	Emit       func(protocol.SessionEvent) error
	mu         sync.Mutex
	sessions   map[string]*agent
}

type agent struct {
	launch      protocol.SessionLaunch
	ctx         context.Context
	cancel      context.CancelFunc
	done, ready chan struct{}
	cli         Paseo
	id          string
	mu          sync.Mutex
	seq         uint64
	turn        int
	running     bool
	last        protocol.ActivityReport
}

func (r *Runner) Active() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.sessions) }

func (r *Runner) Close() {
	r.mu.Lock()
	var pending []<-chan struct{}
	for _, a := range r.sessions {
		a.cancel()
		pending = append(pending, a.done)
	}
	r.mu.Unlock()
	for _, done := range pending {
		<-done
	}
}

func (r *Runner) Handle(ctx context.Context, p protocol.Payload) (protocol.Payload, error) {
	var id string
	switch req := p.(type) {
	case *protocol.SessionLaunch:
		return r.launch(ctx, *req)
	case *protocol.ModelsList:
		models, err := (Paseo{Path: r.Path}).Models(ctx, req.Harness)
		if err != nil && r.Harnesses.Sources[req.Harness].Models != nil {
			models, err = r.Harnesses.Sources[req.Harness].Models, nil
		}
		return protocol.SessionResult{Models: models}, err
	case *protocol.SessionSend:
		id = req.SessionID
	case *protocol.SessionCompact:
		id = req.SessionID
	case *protocol.SessionStop:
		id = req.SessionID
	case *protocol.SessionActivity:
		id = req.SessionID
	case *protocol.SessionTranscript:
		id = req.SessionID
	case *protocol.SessionUsage:
		id = req.SessionID
		if id == "" {
			return r.usage(ctx, Paseo{Path: r.Path}, *req, "")
		}
	default:
		return nil, fmt.Errorf("unexpected %s", p.FrameType())
	}
	r.mu.Lock()
	a := r.sessions[id]
	r.mu.Unlock()
	if _, stop := p.(*protocol.SessionStop); stop {
		if a != nil {
			a.cancel()
			select {
			case <-a.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return protocol.Ack{}, nil
	}
	if a == nil {
		return nil, errors.New("unknown session")
	}
	select {
	case <-a.ready:
	case <-a.ctx.Done():
		return nil, a.ctx.Err()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch req := p.(type) {
	case *protocol.SessionSend:
		if err := a.cli.send(a.ctx, a.id, *req, false); err != nil {
			return nil, err
		}
		if !a.running {
			a.turn++
			a.running = true
			r.event(a, protocol.SessionEvent{Kind: protocol.EventTurnStarted})
		}
		return protocol.Ack{}, nil
	case *protocol.SessionCompact:
		r.event(a, protocol.SessionEvent{Kind: protocol.EventCompacting})
		if err := a.cli.send(a.ctx, a.id, protocol.SessionSend{Message: "/compact"}, true); err != nil {
			return nil, err
		}
		r.event(a, protocol.SessionEvent{Kind: protocol.EventSessionCompacted})
		return protocol.SessionResult{Compact: &protocol.CompactResult{SessionID: id, Method: "/compact", CompactedAt: time.Now().UTC()}}, nil
	case *protocol.SessionActivity:
		if err := r.refresh(a); err != nil {
			return nil, err
		}
		report := a.last
		return protocol.SessionResult{Activity: &report}, nil
	case *protocol.SessionTranscript:
		messages, err := a.cli.logs(a.ctx, a.id, req.Limit)
		return protocol.SessionResult{Transcript: messages}, err
	case *protocol.SessionUsage:
		return r.usage(a.ctx, a.cli, *req, a.id)
	}
	return nil, errors.New("unknown command")
}

func (r *Runner) usage(ctx context.Context, cli Paseo, req protocol.SessionUsage, id string) (protocol.Payload, error) {
	report, err := cli.Usage(ctx, req, id, r.Ledger.Accounts[req.SubscriptionID])
	if err != nil {
		return nil, err
	}
	return protocol.SessionResult{Usage: &report}, r.Ledger.Meter(report)
}

func (r *Runner) event(a *agent, e protocol.SessionEvent) {
	a.seq++
	e.Seq = a.seq
	e.Timestamp = time.Now().UTC()
	e.SessionID = a.launch.SessionID
	e.Harness = a.launch.Harness
	e.Machine = r.Ledger.Machine
	e.Project = a.launch.Project
	e.Room = a.launch.Room
	e.Model = a.launch.Model
	e.Role = a.launch.Role
	e.TaskID = a.launch.TaskID
	if err := r.Emit(e); err != nil {
		log.Printf("session event: %v", err)
	}
}

func (r *Runner) refresh(a *agent) error {
	state, err := a.cli.inspect(a.ctx, a.id)
	if err != nil {
		return err
	}
	report := protocol.ActivityReport{SessionID: a.launch.SessionID, State: protocol.StateIdle, CurrentTurn: a.turn, LastEventAt: state.UpdatedAt}
	if report.LastEventAt.IsZero() {
		report.LastEventAt = time.Now().UTC()
	}
	if state.LastUsage != nil {
		report.ContextTokens = state.LastUsage.InputTokens + state.LastUsage.OutputTokens
	}
	switch state.Status {
	case "running", "initializing", "starting":
		report.State = protocol.StateRunning
	case "waiting", "waiting_for_input", "waiting_for_permission":
		report.State = protocol.StateWaiting
	case "error", "failed", "closed":
		report.State = protocol.StateExited
	case "compacting":
		report.State = protocol.StateCompacting
	}
	a.last = report
	if !a.running || report.State != protocol.StateIdle && report.State != protocol.StateExited {
		return nil
	}
	messages, err := a.cli.logs(a.ctx, a.id, 100)
	if err != nil {
		return err
	}
	var output string
	start := 0
	for i, msg := range messages {
		if msg.Role == "user" {
			start = i + 1
		}
	}
	for _, msg := range messages[start:] {
		switch msg.Role {
		case "assistant":
			output += msg.Content
		case "tool":
			r.event(a, protocol.SessionEvent{Kind: protocol.EventToolCall, ToolName: msg.ToolName})
		}
	}
	if u := state.LastUsage; u != nil {
		sample := protocol.UsageSample{
			Model: state.Model, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
			CacheReadTokens: u.CachedInputTokens, CacheWriteTokens: u.CacheWriteTokens,
			DollarAmount: u.TotalCostUSD, Timestamp: report.LastEventAt,
		}
		if err := r.Ledger.Usage(a.launch, fmt.Sprintf("%s:%d", a.id, a.turn), sample); err != nil {
			return err
		}
	}
	a.running = false
	r.event(a, protocol.SessionEvent{Kind: protocol.EventTurnFinished, LastOutput: output, Status: state.Status})
	if report.State == protocol.StateIdle {
		r.event(a, protocol.SessionEvent{Kind: protocol.EventSessionIdle})
	} else {
		a.cancel()
	}
	return nil
}

func (r *Runner) launch(ctx context.Context, l protocol.SessionLaunch) (protocol.Payload, error) {
	if l.Mode != protocol.ModeAutonomous {
		return nil, errors.New("expected autonomous session")
	}
	project := l.Project
	if project == "" {
		project = l.Room
	}
	if project == "" {
		project = l.SessionID
	}
	cwd, err := sandbox.Project(r.Root, project)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	a := &agent{launch: l, ctx: ctx, cancel: cancel, done: make(chan struct{}), ready: make(chan struct{})}
	r.mu.Lock()
	if r.sessions == nil {
		r.sessions = make(map[string]*agent)
	}
	if r.sessions[l.SessionID] != nil {
		r.mu.Unlock()
		cancel()
		return nil, errors.New("session already active")
	}
	r.sessions[l.SessionID] = a
	r.mu.Unlock()
	started := make(chan error, 1)
	go func() {
		defer func() {
			cancel()
			r.mu.Lock()
			delete(r.sessions, l.SessionID)
			r.mu.Unlock()
			close(a.done)
		}()
		if err := r.run(a, cwd, started); err != nil {
			started <- err
		}
	}()
	if err := <-started; err != nil {
		<-a.done
		return nil, err
	}
	return protocol.SessionResult{Handle: &protocol.SessionHandle{SessionID: l.SessionID, Harness: l.Harness, StateDir: a.cli.Box.State, SupervisorID: a.id, StartedAt: time.Now().UTC()}}, nil
}

func (r *Runner) run(a *agent, cwd string, started chan<- error) error {
	l := a.launch
	bin, err := r.Harnesses.Autonomous(a.ctx, l.Harness, true)
	if err != nil {
		return err
	}
	state := filepath.Join(r.Root, "state", "sessions", rand.Text()[:12])
	socket := filepath.Join(state, "p.sock")
	runtime := append([]string{filepath.Dir(bin)}, r.Runtime...)
	for _, skill := range l.Skills {
		if path := session.SkillPath(skill); filepath.IsAbs(path) {
			if _, e := os.Stat(path); e == nil {
				runtime = append(runtime, path)
			}
		}
	}
	env := r.Bindings.Env(l, nil)
	env = append(env, "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"), "PASEO_LISTEN="+socket, "PASEO_RELAY_ENABLED=false", "PASEO_HOME="+filepath.Join(state, "paseo"))
	for _, k := range l.Sandbox.EnvAllowlist {
		if v, ok := os.LookupEnv(k); ok && !strings.HasPrefix(k, "CONTINUUM_") {
			env = append(env, k+"="+v)
		}
	}
	box := &sandbox.Plan{Project: cwd, State: state, Runtime: runtime, Env: env}
	a.cli = Paseo{Path: r.Path, Box: box, Socket: socket}
	daemon, err := a.cli.command(a.ctx, "daemon", "run", "--home", filepath.Join(state, "paseo"))
	if err != nil {
		return err
	}
	daemon.Stderr = os.Stderr
	if err = daemon.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	go func() { daemon.Wait(); close(exited) }()
	defer func() { a.cancel(); <-exited }()
	if err := a.cli.await(a.ctx, l.Harness, exited); err != nil {
		return err
	}
	a.id, err = a.cli.start(a.ctx, l)
	if err != nil {
		return err
	}
	a.running = true
	a.turn = 1
	r.event(a, protocol.SessionEvent{Kind: protocol.EventLaunched})
	r.event(a, protocol.SessionEvent{Kind: protocol.EventTurnStarted})
	close(a.ready)
	started <- nil
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	reason := protocol.ExitClean
	for {
		select {
		case <-a.ctx.Done():
		case <-exited:
			if a.ctx.Err() == nil {
				reason = protocol.ExitTransientError
			}
		case <-tick.C:
			a.mu.Lock()
			if a.running {
				if err := r.refresh(a); err != nil && a.ctx.Err() == nil {
					log.Printf("inspect %s: %v", l.SessionID, err)
				}
			}
			a.mu.Unlock()
			continue
		}
		a.cancel()
		a.mu.Lock()
		r.event(a, protocol.SessionEvent{Kind: protocol.EventExited, ExitReason: reason})
		a.mu.Unlock()
		return nil
	}
}
