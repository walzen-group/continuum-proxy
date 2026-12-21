// Package interactive implements continuum-proxy --interactive terminal sessions.
// Room mode is available anywhere; Project mode is offered only when the current
// working directory belongs to a configured project checkout on this machine.
package interactive

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/config"
	clients "github.com/walzen-group/continuum-proxy/internal/harness"
	"github.com/walzen-group/continuum-proxy/internal/sandbox"
)

const (
	ModeRoom    = "room"
	ModeProject = "project"
)

var (
	// SupportedHarnesses lists the harnesses offered by --interactive.
	SupportedHarnesses = []string{"claude", "agy", "pi"}

	ErrProjectModeUnavailable = errors.New("project mode is only available inside a configured project checkout")
	ErrUnsupportedHarness     = errors.New("unsupported interactive harness (choose claude, agy, or pi)")
	ErrDisconnected           = errors.New("disconnected from Main; interactive session ended while Main kept the transcript and room log")
)

// Options configures an interactive terminal launch.
type Options struct {
	Manager    *clients.Manager
	Config     *config.Config
	Cwd        string
	Harness    string
	Mode       string
	Room       string
	Project    string
	BridgeURL  string
	Launcher   sandbox.Launcher
	Disconnect <-chan struct{}
	In         io.Reader
	Out        io.Writer
	Err        io.Writer
	// ResolveProgram optionally overrides binary/arg resolution (useful in tests).
	ResolveProgram func(harness, mode, target, seatDir string) (string, []string, error)
}

// SessionInfo reports the chosen harness, mode, and isolated seat folder.
type SessionInfo struct {
	Harness   string
	Mode      string
	Project   string
	Room      string
	SeatDir   string
	WorkDir   string
	ExitError error
}

// MatchProjectCheckout returns the configured project name and resolved checkout
// root when cwd lies inside a configured project checkout on this machine.
func MatchProjectCheckout(cfg *config.Config, cwd string) (project, checkoutRoot string, ok bool) {
	if cfg == nil || cwd == "" {
		return "", "", false
	}
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		return "", "", false
	}
	resolvedCwd, err := filepath.EvalSymlinks(absCwd)
	if err != nil {
		resolvedCwd = filepath.Clean(absCwd)
	}
	// Sort project names for deterministic selection if paths ever nest.
	names := make([]string, 0, len(cfg.Projects))
	for name := range cfg.Projects {
		names = append(names, name)
	}
	slices.Sort(names)

	bestLen := -1
	for _, name := range names {
		raw := strings.TrimSpace(cfg.Projects[name].CheckoutPath)
		if raw == "" {
			continue
		}
		absRoot, err := filepath.Abs(raw)
		if err != nil {
			continue
		}
		resolvedRoot, err := filepath.EvalSymlinks(absRoot)
		if err != nil {
			resolvedRoot = filepath.Clean(absRoot)
		}
		rel, err := filepath.Rel(resolvedRoot, resolvedCwd)
		if err == nil && filepath.IsLocal(rel) && len(resolvedRoot) > bestLen {
			bestLen = len(resolvedRoot)
			project = name
			checkoutRoot = resolvedRoot
			ok = true
		}
	}
	return project, checkoutRoot, ok
}

// AvailableModes returns ["room"] outside configured project checkouts, and
// ["room", "project"] when cwd belongs to a configured checkout.
func AvailableModes(cfg *config.Config, cwd string) []string {
	if _, _, ok := MatchProjectCheckout(cfg, cwd); ok {
		return []string{ModeRoom, ModeProject}
	}
	return []string{ModeRoom}
}

// Run prompts for harness and mode (when not supplied), creates a separate seat
// folder under <root>/state/seats/, launches the agent through internal/sandbox,
// and exits cleanly on disconnect while Main retains the transcript and room log.
func Run(ctx context.Context, opts Options) (SessionInfo, error) {
	var info SessionInfo
	if opts.Config == nil {
		return info, errors.New("proxy config is required")
	}
	cwd := opts.Cwd
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return info, err
		}
	}
	in := opts.In
	if in == nil {
		in = os.Stdin
	}
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	errOut := opts.Err
	if errOut == nil {
		errOut = os.Stderr
	}
	reader := bufio.NewReader(in)

	matchedProject, checkoutRoot, inCheckout := MatchProjectCheckout(opts.Config, cwd)
	modes := AvailableModes(opts.Config, cwd)

	harness := strings.ToLower(strings.TrimSpace(opts.Harness))
	if harness == "" {
		var err error
		harness, err = promptChoice(reader, out, "Select harness (claude, agy, pi)", SupportedHarnesses)
		if err != nil {
			return info, err
		}
	}
	harness = normalizeInteractiveHarness(harness)
	if !slices.Contains(SupportedHarnesses, harness) {
		return info, fmt.Errorf("%w: %q", ErrUnsupportedHarness, harness)
	}

	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode == "" {
		var err error
		mode, err = promptChoice(reader, out, fmt.Sprintf("Select mode (%s)", strings.Join(modes, ", ")), modes)
		if err != nil {
			return info, err
		}
	}
	switch mode {
	case ModeRoom:
	case ModeProject:
		if !inCheckout {
			return info, fmt.Errorf("%w (cwd: %s)", ErrProjectModeUnavailable, cwd)
		}
		if opts.Project != "" && opts.Project != matchedProject {
			return info, fmt.Errorf("%w (cwd belongs to %q, not %q)", ErrProjectModeUnavailable, matchedProject, opts.Project)
		}
	default:
		return info, fmt.Errorf("unknown mode %q (available: %s)", mode, strings.Join(modes, ", "))
	}

	room := strings.TrimSpace(opts.Room)
	project := ""
	if mode == ModeProject {
		project = matchedProject
	} else if room == "" {
		fmt.Fprint(out, "Room name: ")
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return info, err
		}
		room = strings.TrimSpace(line)
		if room == "" {
			return info, errors.New("room name is required in room mode")
		}
	}

	seatName := fmt.Sprintf("interactive-%d-%s", time.Now().Unix(), strings.ToLower(rand.Text()[:6]))
	seatDir := filepath.Join(opts.Config.Root, "state", "seats", seatName)
	if err := os.MkdirAll(seatDir, 0o700); err != nil {
		return info, err
	}
	// Keep interactive session metadata strictly inside its seat folder, never in project checkouts.
	meta := fmt.Sprintf("harness=%s\nmode=%s\nroom=%s\nproject=%s\n", harness, mode, room, project)
	if err := os.WriteFile(filepath.Join(seatDir, "session.meta"), []byte(meta), 0o600); err != nil {
		return info, err
	}

	workDir := seatDir
	if mode == ModeProject {
		workDir = checkoutRoot
	}

	launcher := opts.Launcher
	if launcher == nil {
		launcher = sandbox.New()
	}
	policy := sandbox.PolicyFor(opts.Config, project)
	policy.WorkFolder = workDir
	policy.SeatFolder = seatDir
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + seatDir,
		"TERM=" + termOrDefault(),
		"CONTINUUM_ROOT=" + opts.Config.Root,
		"CONTINUUM_INTERACTIVE=1",
		"CONTINUUM_MODE=" + mode,
	}
	if opts.BridgeURL != "" {
		env = append(env, "CONTINUUM_URL="+opts.BridgeURL)
	}
	if room != "" {
		env = append(env, "CONTINUUM_ROOM="+room)
	}
	policy.Env = append(env, clients.RuntimeEnv(opts.Config.Root)...)

	resolve := opts.ResolveProgram
	if resolve == nil {
		resolve = defaultInteractiveProgram
	}
	target := room
	if mode == ModeProject {
		target = project
	}
	program, args, err := resolve(harness, mode, target, seatDir)
	if err != nil {
		return info, err
	}

	if opts.ResolveProgram == nil {
		manager := opts.Manager
		if manager == nil {
			manager, err = clients.NewManager(opts.Config.Root, clients.ManagerOptions{Versions: opts.Config.Harnesses.Versions, GitHubToken: os.Getenv("GITHUB_TOKEN")})
			if err != nil {
				return info, err
			}
		}
		program, err = manager.Ensure(ctx, harness)
		if err != nil {
			return info, err
		}
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd, err := launcher.Command(runCtx, policy, program, args)
	if err != nil {
		return info, err
	}
	cmd.Stdin = in
	cmd.Stdout = out
	cmd.Stderr = errOut
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return cmd.Process.Signal(os.Interrupt)
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second

	if err := cmd.Start(); err != nil {
		closeExtraFiles(cmd)
		return info, err
	}
	closeExtraFiles(cmd)

	info = SessionInfo{
		Harness: harness,
		Mode:    mode,
		Project: project,
		Room:    room,
		SeatDir: seatDir,
		WorkDir: workDir,
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	if opts.Disconnect == nil {
		info.ExitError = <-done
		return info, info.ExitError
	}

	select {
	case err := <-done:
		info.ExitError = err
		return info, err
	case <-opts.Disconnect:
		cancel()
		info.ExitError = <-done
		fmt.Fprintln(errOut, ErrDisconnected.Error())
		return info, ErrDisconnected
	}
}

func promptChoice(reader *bufio.Reader, out io.Writer, label string, allowed []string) (string, error) {
	fmt.Fprintf(out, "%s: ", label)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	choice := strings.ToLower(strings.TrimSpace(line))
	choice = normalizeInteractiveHarness(choice)
	if choice == "" {
		return "", errors.New("selection cancelled")
	}
	if !slices.Contains(allowed, choice) {
		return "", fmt.Errorf("invalid selection %q (allowed: %s)", choice, strings.Join(allowed, ", "))
	}
	return choice, nil
}

func normalizeInteractiveHarness(h string) string {
	switch strings.ToLower(strings.TrimSpace(h)) {
	case "claude-code", "claudecode", "claude code":
		return "claude"
	default:
		return strings.ToLower(strings.TrimSpace(h))
	}
}

func defaultInteractiveProgram(harness, mode, target, _ string) (string, []string, error) {
	if !slices.Contains(SupportedHarnesses, harness) {
		return "", nil, fmt.Errorf("%w: %q", ErrUnsupportedHarness, harness)
	}
	_ = mode
	_ = target
	return harness, nil, nil
}

func closeExtraFiles(cmd *exec.Cmd) {
	for _, f := range cmd.ExtraFiles {
		if f != nil {
			_ = f.Close()
		}
	}
}

func termOrDefault() string {
	if t := os.Getenv("TERM"); t != "" {
		return t
	}
	return "xterm-256color"
}
