package interactive

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/config"
	"github.com/walzen-group/continuum-proxy/internal/sandbox"
)

type fakeLauncher struct {
	lastPolicy sandbox.Policy
	err        error
}

func (f *fakeLauncher) Check() error { return f.err }
func (f *fakeLauncher) Command(ctx context.Context, p sandbox.Policy, program string, args []string) (*exec.Cmd, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.lastPolicy = p
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = p.Env
	cmd.Dir = p.WorkFolder
	return cmd, nil
}

func TestInteractiveModeRestrictsProjectModeToCheckout(t *testing.T) {
	root := t.TempDir()
	checkout := filepath.Join(t.TempDir(), "atlas")
	subDir := filepath.Join(checkout, "src")
	sibling := checkout + "-other"
	outside := t.TempDir()
	for _, dir := range []string{subDir, sibling} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cfg := &config.Config{
		Root:        root,
		MachineName: "Birch",
		Projects: map[string]config.ProjectConfig{
			"atlas": {CheckoutPath: checkout, AllowedRoles: []string{"coder"}, Capabilities: []string{"git"}},
		},
	}

	// Outside checkout and sibling prefix directory allow ONLY Room mode.
	for _, dir := range []string{outside, sibling} {
		modes := AvailableModes(cfg, dir)
		if !slices.Equal(modes, []string{ModeRoom}) {
			t.Fatalf("cwd %s: modes=%v, want [room]", dir, modes)
		}
		_, err := Run(t.Context(), Options{
			Config:   cfg,
			Cwd:      dir,
			Harness:  "claude",
			Mode:     ModeProject,
			Launcher: &fakeLauncher{},
			In:       strings.NewReader(""),
			Out:      &bytes.Buffer{},
			Err:      &bytes.Buffer{},
		})
		if !errors.Is(err, ErrProjectModeUnavailable) {
			t.Fatalf("cwd %s: got %v, want ErrProjectModeUnavailable", dir, err)
		}
	}

	// Inside configured checkout subdirectory, both Room and Project modes are offered.
	if modes := AvailableModes(cfg, subDir); !slices.Equal(modes, []string{ModeRoom, ModeProject}) {
		t.Fatalf("inside checkout modes=%v, want [room project]", modes)
	}

	// Unsupported interactive harness (e.g. vibe) is rejected.
	if _, err := Run(t.Context(), Options{
		Config:   cfg,
		Cwd:      outside,
		Harness:  "vibe",
		Mode:     ModeRoom,
		Room:     "studio",
		Launcher: &fakeLauncher{},
		In:       strings.NewReader(""),
		Out:      &bytes.Buffer{},
		Err:      &bytes.Buffer{},
	}); !errors.Is(err, ErrUnsupportedHarness) {
		t.Fatalf("got %v, want ErrUnsupportedHarness", err)
	}

	// Room mode works anywhere with its own seat folder.
	launcher := &fakeLauncher{}
	var out, errBuf bytes.Buffer
	info, err := Run(t.Context(), Options{
		Config:   cfg,
		Cwd:      outside,
		Harness:  "pi",
		Mode:     ModeRoom,
		Room:     "studio",
		Launcher: launcher,
		In:       strings.NewReader(""),
		Out:      &out,
		Err:      &errBuf,
		ResolveProgram: func(harness, mode, target, seatDir string) (string, []string, error) {
			return "/bin/sh", []string{"-c", "printf 'ok:%s:%s' \"$1\" \"$2\"", "sh", harness, target}, nil
		},
	})
	if err != nil {
		t.Fatalf("room mode failed: %v", err)
	}
	if !strings.HasPrefix(info.SeatDir, filepath.Join(root, "state", "seats", "interactive-")) {
		t.Fatalf("seat dir not isolated: %q", info.SeatDir)
	}
	if out.String() != "ok:pi:studio" {
		t.Fatalf("output=%q, want ok:pi:studio", out.String())
	}

	// Project mode writes session metadata ONLY to the seat folder and exits cleanly on disconnect.
	disconnect := make(chan struct{})
	go func() {
		time.Sleep(40 * time.Millisecond)
		close(disconnect)
	}()
	projInfo, err := Run(t.Context(), Options{
		Config:     cfg,
		Cwd:        subDir,
		Harness:    "agy",
		Mode:       ModeProject,
		Launcher:   launcher,
		Disconnect: disconnect,
		In:         strings.NewReader(""),
		Out:        &bytes.Buffer{},
		Err:        &errBuf,
		ResolveProgram: func(_, _, _, _ string) (string, []string, error) {
			return "/bin/sh", []string{"-c", "sleep 10"}, nil
		},
	})
	if !errors.Is(err, ErrDisconnected) {
		t.Fatalf("expected ErrDisconnected, got %v", err)
	}
	if projInfo.Project != "atlas" || !strings.HasPrefix(projInfo.SeatDir, filepath.Join(root, "state", "seats", "interactive-")) {
		t.Fatalf("unexpected project session info: %+v", projInfo)
	}
	if _, err := os.Stat(filepath.Join(checkout, "session.meta")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("interactive session settings must never be written into the project checkout")
	}
}
