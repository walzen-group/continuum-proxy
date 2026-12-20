package harness

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/config"
	"github.com/walzen-group/continuum-proxy/internal/sandbox"
	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

type stubLauncher struct {
	lastPolicy sandbox.Policy
}

func (s *stubLauncher) Check() error { return nil }
func (s *stubLauncher) Command(ctx context.Context, p sandbox.Policy, program string, args []string) (*exec.Cmd, error) {
	s.lastPolicy = p
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = p.Env
	cmd.Dir = p.WorkFolder
	return cmd, nil
}

type stubPaseo struct {
	lastMethod string
}

func (p *stubPaseo) Handle(_ context.Context, req v1.HarnessRequest) v1.HarnessResponse {
	p.lastMethod = req.Method
	return v1.HarnessResponse{DaemonVersion: "paseo-test"}
}

func TestRunnerSeatIsolationLifecycleAndModes(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(t.TempDir(), "atlas")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Root:        root,
		MachineName: "Birch",
		HarnessMode: "direct",
		Projects: map[string]config.ProjectConfig{
			"atlas": {CheckoutPath: work, AllowedRoles: []string{"coder"}, Capabilities: []string{"git"}},
		},
	}
	launcher := &stubLauncher{}
	r, err := New(Options{
		Config:    cfg,
		Launcher:  launcher,
		BridgeURL: "unix:///tmp/cli.sock",
		ResolveProgram: func(_ *v1.StartAgent, _ string) (string, []string, error) {
			return "/bin/sh", []string{"-c", "cat"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Refuse seat bundle paths escaping the seat directory.
	if _, err := r.PrepareSeat("session-9", &v1.SeatBundle{Files: map[string][]byte{"../escape": []byte("no")}}); err == nil {
		t.Fatal("expected seat path traversal refusal")
	}

	startRes := r.Handle(t.Context(), v1.HarnessRequest{
		Method:    "start",
		SessionID: 42,
		Start: &v1.StartAgent{
			Title:   "continuum-42",
			Harness: "pi",
			Project: "atlas",
			Prompt:  "hello",
		},
		Seat: &v1.SeatBundle{
			Files:       map[string][]byte{"pi-system.md": []byte("sys"), "session.secret": []byte("tok")},
			Skills:      map[string][]byte{"skills/review/SKILL.md": []byte("skill")},
			ReaderFiles: map[string][]byte{"reader.md": []byte("reader")},
		},
	})
	if startRes.Error != "" || startRes.AgentID == "" {
		t.Fatalf("start failed: %+v", startRes)
	}
	seatDir := filepath.Join(root, "state", "seats", "session-42")
	if _, err := os.Stat(filepath.Join(seatDir, "skills", "review", "SKILL.md")); err != nil {
		t.Fatalf("expected skill written in seat: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, "pi-system.md")); !os.IsNotExist(err) {
		t.Fatal("seat files must never be written into project checkout")
	}
	if launcher.lastPolicy.SeatFolder != seatDir || launcher.lastPolicy.WorkFolder != work {
		t.Fatalf("unexpected policy dirs: %+v", launcher.lastPolicy)
	}

	if list := r.Handle(t.Context(), v1.HarnessRequest{Method: "list"}); len(list.Live) != 1 {
		t.Fatalf("expected 1 live agent, got %+v", list)
	}
	if p := r.Handle(t.Context(), v1.HarnessRequest{Method: "prompt", AgentID: startRes.AgentID, Prompt: "world"}); p.Error != "" {
		t.Fatalf("prompt failed: %+v", p)
	}
	if c := r.Handle(t.Context(), v1.HarnessRequest{Method: "compact", AgentID: startRes.AgentID}); c.Error != "" {
		t.Fatalf("compact failed: %+v", c)
	}
	if runtime.GOOS != "windows" {
		if err := r.Pause(startRes.AgentID); err != nil {
			t.Fatalf("pause failed: %v", err)
		}
		if err := r.Resume(startRes.AgentID); err != nil {
			t.Fatalf("resume failed: %v", err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	var trBytes []byte
	for time.Now().Before(deadline) {
		trBytes, _ = os.ReadFile(filepath.Join(seatDir, "transcript.log"))
		if strings.Contains(string(trBytes), "hello") && strings.Contains(string(trBytes), "world") && strings.Contains(string(trBytes), "/compact") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !strings.Contains(string(trBytes), "hello") || !strings.Contains(string(trBytes), "world") || !strings.Contains(string(trBytes), "/compact") {
		t.Fatalf("unexpected transcript before close: %q", trBytes)
	}
	if cl := r.Handle(t.Context(), v1.HarnessRequest{Method: "close", AgentID: startRes.AgentID}); cl.Error != "" {
		t.Fatalf("close failed: %+v", cl)
	}
	// Wait briefly for Wait goroutine to record stopped status.
	stopDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(stopDeadline) {
		if st := r.Handle(t.Context(), v1.HarnessRequest{Method: "stopped"}); len(st.Stopped) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st := r.Handle(t.Context(), v1.HarnessRequest{Method: "stopped"}); len(st.Stopped) != 1 {
		t.Fatalf("expected 1 stopped agent, got %+v", st)
	}
	if kept := r.Handle(t.Context(), v1.HarnessRequest{Method: "kept_folders"}); len(kept.Folders) != 1 {
		t.Fatalf("expected 1 kept folder, got %+v", kept)
	}
	if arch := r.Handle(t.Context(), v1.HarnessRequest{Method: "archive_workspaces", Cwd: seatDir}); arch.Error != "" {
		t.Fatalf("archive failed: %+v", arch)
	}
	imp := r.Handle(t.Context(), v1.HarnessRequest{Method: "import", SessionID: 43, Transcript: "imported", Title: "continuum-43"})
	if imp.Error != "" || imp.AgentID == "" {
		t.Fatalf("import failed: %+v", imp)
	}
	if dv := r.Handle(t.Context(), v1.HarnessRequest{Method: "daemon_version"}); dv.DaemonVersion != v1.Version {
		t.Fatalf("unexpected daemon_version: %+v", dv)
	}

	// Paseo mode delegates cleanly when configured.
	paseo := &stubPaseo{}
	cfgPaseo := *cfg
	cfgPaseo.HarnessMode = "paseo"
	rPaseo, err := New(Options{Config: &cfgPaseo, Launcher: launcher, Paseo: paseo})
	if err != nil {
		t.Fatal(err)
	}
	if res := rPaseo.Handle(t.Context(), v1.HarnessRequest{Method: "daemon_version"}); res.DaemonVersion != "paseo-test" || paseo.lastMethod != "daemon_version" {
		t.Fatalf("unexpected paseo delegation: %+v", res)
	}

	// Windows sandbox explicitly refuses launch.
	rWin, err := New(Options{
		Config:   cfg,
		Launcher: sandbox.ForOS("windows"),
		ResolveProgram: func(_ *v1.StartAgent, _ string) (string, []string, error) {
			return "claude", nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	winRes := rWin.Handle(t.Context(), v1.HarnessRequest{
		Method:    "start",
		SessionID: 99,
		Start:     &v1.StartAgent{Title: "continuum-99", Harness: "claude", Project: "atlas"},
	})
	if !strings.Contains(winRes.Error, "windows") {
		t.Fatalf("expected explicit Windows refusal, got %+v", winRes)
	}
}
