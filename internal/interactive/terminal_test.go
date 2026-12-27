package interactive_test

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/walzen-group/continuum-proxy/internal/buffer"
	"github.com/walzen-group/continuum-proxy/internal/harnesses"
	"github.com/walzen-group/continuum-proxy/internal/interactive"
	"github.com/walzen-group/continuum-proxy/internal/session"
	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestTerminal_NativePlan(t *testing.T) {
	root := t.TempDir()
	bin, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	if _, err := (interactive.Options{Harness: "pi", Room: "r", Project: "p"}).Register(); err == nil {
		t.Fatal("two scopes")
	}
	for _, name := range harnesses.Names {
		o := interactive.Options{Harness: name, Project: "p"}
		event, e := o.Register()
		if e != nil || event.Role != "project" {
			t.Fatal(event, e)
		}
		l := protocol.SessionLaunch{Mode: protocol.ModeInteractive, Harness: name, SessionID: event.SessionID, Instructions: "hello", Skills: []protocol.SkillSpec{{Name: "tools", Dir: "skills"}}, Daemon: protocol.DaemonBindings{SessionToken: "secret"}}
		m := harnesses.Manager{Root: root, Sources: map[string]harnesses.Source{name: {Path: bin}}}
		plan, e := interactive.Prepare(t.Context(), &m, session.Bindings{API: "origin"}, l, []string{"--native"})
		if e != nil {
			t.Fatal(e)
		}
		if plan.Binary != bin || plan.Args[len(plan.Args)-1] != "--native" || !slices.Contains(plan.Env, "CONTINUUM_SECRET=secret") || !slices.Contains(plan.Env, "CONTINUUM_SKILLS=skills") || !slices.Contains(plan.Env, "CONTINUUM_INSTRUCTIONS=hello") {
			t.Fatal(name, plan.Args)
		}
	}
}

func TestUsage_TranscriptTail(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	root := t.TempDir()
	q, e := buffer.Open(root, "m")
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(root, "usage.jsonl")
	if e = os.WriteFile(path, []byte("{\"input_tokens\":10}\n"), 0600); e != nil {
		t.Fatal(e)
	}
	plan := interactive.Plan{Binary: "/bin/sh", Args: []string{"-c", `printf '%s' '{"message":{"usage":{"input_tokens":3,"cache_read_input_tokens":7}}}' >> "$FILE"`}, Env: []string{"FILE=" + path}, Transcript: path, Launch: protocol.SessionLaunch{SessionID: "s", SubscriptionID: "seat", Harness: "claude-code"}}
	if err := plan.Run(t.Context(), session.Ledger{Queue: q, Machine: "m"}); err != nil {
		t.Fatal(err)
	}
	file, v, err := q.Head()
	if err != nil || v == nil {
		t.Fatal(err)
	}
	u := v.(*protocol.UsageEntry)
	if u.InputTokens != 3 || u.CacheReadTokens != 7 {
		t.Fatal(u)
	}
	if e = q.Ack(file); e != nil {
		t.Fatal(e)
	}
	if _, v, err = q.Head(); v != nil || err != nil {
		t.Fatal(v, err)
	}
}
