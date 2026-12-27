package client_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/walzen-group/continuum-proxy/internal/client"
	"github.com/walzen-group/continuum-proxy/internal/interactive"
	"github.com/walzen-group/continuum-proxy/internal/pairing"
	"github.com/walzen-group/continuum-proxy/protocol"
)

type wire struct {
	t    *testing.T
	ctx  context.Context
	ws   *websocket.Conn
	root string
	done chan error
}

func (w *wire) send(id string, v protocol.Payload) {
	w.t.Helper()
	data, e := protocol.Encode(id, "desk", time.Now(), v)
	if e != nil {
		w.t.Fatal(e)
	}
	if e = w.ws.Write(w.ctx, websocket.MessageText, data); e != nil {
		w.t.Fatal(e)
	}
}
func (w *wire) read() (string, protocol.Payload) {
	w.t.Helper()
	_, data, e := w.ws.Read(w.ctx)
	if e != nil {
		w.t.Fatal(e)
	}
	env, v, e := protocol.Decode(data)
	if e != nil {
		w.t.Fatal(e)
	}
	if err, ok := v.(*protocol.Error); ok {
		w.t.Fatal(err)
	}
	return env.ID, v
}

func connect(t *testing.T, terminal *interactive.Options, modules []protocol.ModuleManifest) *wire {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("Linux fake process tree")
	}
	root := t.TempDir()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	scripts := map[string]string{
		"bwrap": `while [ "$1" != "--" ]; do shift; done
shift
exec "$@"`,
		"pi": `if [ "$1" = "--version" ]; then echo 1.2; exit; fi
[ "$CONTINUUM_SECRET" = token ] || exit 23
echo '{"message":{"model":"test","usage":{"input":5,"output":9}}}' > "$2/session.jsonl"`,
		"paseo": `case "$1" in
 daemon) echo "$$" > "$HOME/pid"; : > "$PASEO_LISTEN"; exec ` + sleep + ` 90;;
esac
shift
if [ "$1" = "--host" ]; then shift 2; fi
case "$1" in
 provider)
 if [ "$2" = ls ]; then
   if [ ! -f "$HOME/boot" ]; then : > "$HOME/boot"; echo DAEMON_UNREACHABLE >&2; exit 1; fi
   if [ ! -f "$HOME/loading" ]; then : > "$HOME/loading"; echo '[{"provider":"pi","status":"loading"}]'; exit; fi
   : > "$HOME/ready"; echo '[{"provider":"pi","status":"available"}]'
 else echo '[{"id":"test","model":"Test"}]'; fi;;
 run) [ -f "$HOME/ready" ] || { echo 'provider not ready' >&2; exit 1; }
 echo "$CONTINUUM_URL $CONTINUUM_EXCHANGER_URL $CONTINUUM_SESSION" > "$HOME/bindings"; echo '{"agentId":"aid"}';;
 send) echo "$*" >> "$HOME/sent";;
 inspect) echo '{"status":"idle","lastUsage":{"inputTokens":12,"outputTokens":4}}';;
 logs) echo '{"items":[{"type":"assistant_message","text":"done"}]}';;
 usage) echo '[{"id":"s","report":{"status":"available","windows":[{"id":"day","usedPct":42}]}}]';;
 *) exit 1;;
esac`,
	}
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(root, name), []byte("#!/bin/sh\n"+script+"\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", root)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	ch := make(chan *websocket.Conn, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, e := websocket.Accept(w, r, nil)
		if e != nil {
			t.Error(e)
			return
		}
		defer conn.CloseNow()
		select {
		case ch <- conn:
		case <-ctx.Done():
		}
		<-ctx.Done()
	}))
	c := &client.Client{Version: "test", Config: client.Config{Root: root, Paseo: "paseo", Modules: modules}, Identity: pairing.Identity{Name: "name", MachineID: "desk", URL: "wss" + strings.TrimPrefix(server.URL, "https"), TLS: server.Client().Transport.(*http.Transport).TLSClientConfig}, Terminal: terminal}
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		server.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("client did not stop")
		}
	})
	w := &wire{root: root, t: t, ctx: ctx, done: done}
	select {
	case w.ws = <-ch:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	id, v := w.read()
	h := v.(*protocol.Hello)
	if len(h.Harnesses) != 1 || len(h.Harnesses[0].Models) != 1 || h.Harnesses[0].Models[0].ID != "test" {
		t.Fatal(h)
	}
	w.send(id, protocol.HelloAck{MachineID: "desk"})
	return w
}

func TestClient_SessionLifecycle(t *testing.T) {
	w := connect(t, nil, nil)
	w.send("launch", protocol.SessionLaunch{Mode: protocol.ModeAutonomous, SessionID: "job", Harness: "pi", Role: "coder", SubscriptionID: "s", Project: "app", InitialPrompt: "hello"})
	events := map[protocol.EventKind]int{}
	var usage, meter bool
	receive := func(id string) protocol.Payload {
		for {
			key, v := w.read()
			switch msg := v.(type) {
			case *protocol.SessionEvent:
				events[msg.Kind]++
				if msg.Kind == protocol.EventTurnFinished && msg.LastOutput != "done" {
					t.Error(msg)
				}
			case *protocol.UsageEntry:
				usage = msg.InputTokens == 12 && msg.SessionID == "job"
				w.send(key, protocol.Ack{})
			case *protocol.MeterSnapshot:
				meter = msg.UsedPct == 42
				w.send(key, protocol.Ack{})
			default:
				if id != key {
					t.Fatalf("reply %s instead of %s", key, id)
				}
				return v
			}
			if id == "telemetry" && usage && meter {
				return nil
			}
		}
	}
	result := receive("launch").(*protocol.SessionResult)
	if result.Handle.SupervisorID != "aid" || events[protocol.EventLaunched] != 1 {
		t.Fatal(result, events)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(result.Handle.StateDir, name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	bindings := strings.Fields(read("bindings"))
	if len(bindings) != 3 || bindings[2] != "job" {
		t.Fatal(bindings)
	}
	for i, target := range []protocol.HTTPTarget{protocol.TargetAPI, protocol.TargetExchanger} {
		reply := make(chan string, 1)
		go func() {
			r, err := http.Post(bindings[i]+"/api/v1/test?x=y", "text/plain", strings.NewReader("hi"))
			if err != nil {
				reply <- err.Error()
				return
			}
			defer r.Body.Close()
			data, _ := io.ReadAll(r.Body)
			reply <- string(data)
		}()
		id, v := w.read()
		req, ok := v.(*protocol.HTTPRequest)
		if !ok || req.Target != target || req.Query != "x=y" || string(req.Body) != "hi" {
			t.Fatal(v)
		}
		w.send(id, protocol.HTTPResponse{StatusCode: 200, Body: []byte("o"), More: true})
		w.send(id, protocol.HTTPChunk{Body: []byte("k")})
		if s := <-reply; s != "ok" {
			t.Fatal(s)
		}
	}
	w.send("activity", protocol.SessionActivity{SessionID: "job"})
	if receive("activity").(*protocol.SessionResult).Activity.State != protocol.StateIdle || events[protocol.EventSessionIdle] != 1 {
		t.Fatal(events)
	}
	w.send("transcript", protocol.SessionTranscript{SessionID: "job", Limit: 1})
	if receive("transcript").(*protocol.SessionResult).Transcript[0].Content != "done" {
		t.Fatal("transcript")
	}
	w.send("usage", protocol.SessionUsage{SessionID: "job", SubscriptionID: "s", Harness: "pi"})
	receive("usage")
	if !usage || !meter {
		receive("telemetry")
	}
	w.send("compact", protocol.SessionCompact{SessionID: "job"})
	receive("compact")
	w.send("send", protocol.SessionSend{SessionID: "job", Message: "again"})
	receive("send")
	if sent := read("sent"); !strings.Contains(sent, "again") || !strings.Contains(sent, "/compact") {
		t.Fatal(sent)
	}
	pid, _ := strconv.Atoi(read("pid"))
	w.send("stop", protocol.SessionStop{SessionID: "job", Force: true})
	receive("stop")
	p, err := os.FindProcess(pid)
	if err == nil && p.Signal(syscall.Signal(0)) == nil {
		t.Error("Paseo still alive")
	}
	if events[protocol.EventUsageSample] != 0 {
		t.Fatal("duplicate charge via session event")
	}
	if events[protocol.EventExited] != 1 {
		t.Fatal(events)
	}
}

func TestClient_ReverseChunks(t *testing.T) {
	mod := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %s", r.URL.RequestURI(), b)
	}))
	defer mod.Close()
	w := connect(t, nil, []protocol.ModuleManifest{{Name: "render", ServiceURL: mod.URL, Transport: protocol.ModuleTransportProxy}})
	w.send("a", protocol.HTTPRequest{Target: protocol.TargetModule, Module: "render", Method: "POST", Path: "/images", Body: []byte("part"), More: true})
	w.send("a", protocol.HTTPChunk{Body: []byte("2")})
	id, v := w.read()
	if id != "a" || string(v.(*protocol.HTTPResponse).Body) != "/images part2" {
		t.Fatal(id, v)
	}
}

func TestClient_TerminalRegistration(t *testing.T) {
	w := connect(t, &interactive.Options{Harness: "pi", Room: "studio"}, nil)
	id, v := w.read()
	e := v.(*protocol.SessionEvent)
	if e.Kind != protocol.EventInteractiveRegister || e.Room != "studio" {
		t.Fatal(v)
	}
	w.send(id, protocol.SessionLaunch{SessionID: e.SessionID, Harness: "pi", Mode: protocol.ModeInteractive, Daemon: protocol.DaemonBindings{SessionToken: "token"}, Role: "room", SubscriptionID: "s"})
	id, v = w.read()
	u := v.(*protocol.UsageEntry)
	if u.OutputTokens != 9 || u.SessionID != e.SessionID {
		t.Fatal(u)
	}
	w.send(id, protocol.Ack{})
	_, v = w.read()
	if v.(*protocol.SessionEvent).Kind != protocol.EventInteractiveUnregister {
		t.Fatal(v)
	}
	if err := <-w.done; err != nil {
		t.Fatal(err)
	}
}
