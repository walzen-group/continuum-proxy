// Package harness launches Claude Code, agy, pi, and vibe inside internal/sandbox
// (or delegates to Paseo when harness_mode = "paseo"), isolating each session's
// rendered seat files under <root>/state/seats/<seat>/.
package harness

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/config"
	"github.com/walzen-group/continuum-proxy/internal/sandbox"
	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

var safeSeatName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// PaseoDriver optionally delegates harness calls when harness_mode = "paseo".
type PaseoDriver interface {
	Handle(context.Context, v1.HarnessRequest) v1.HarnessResponse
}

// Options configures a Runner.
type Options struct {
	Manager       *Manager
	Config        *config.Config
	Launcher      sandbox.Launcher
	Paseo         PaseoDriver
	BridgeURL     string
	DaemonVersion string
	// ResolveProgram maps a harness name ("claude", "agy", "pi", "vibe") to an executable and args.
	ResolveProgram func(start *v1.StartAgent, seatDir string) (string, []string, error)
}

type managedAgent struct {
	id         string
	sessionID  int64
	title      string
	provider   string
	harness    string
	project    string
	seatDir    string
	workDir    string
	transcript string
	status     string
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	logFile    *os.File
	done       chan struct{}
	failed     bool
	errText    string
}

// Runner manages sandboxed local agent processes and seat bundles.
type Runner struct {
	mu            sync.Mutex
	cfg           *config.Config
	manager       *Manager
	launcher      sandbox.Launcher
	paseo         PaseoDriver
	bridgeURL     string
	daemonVersion string
	resolve       func(start *v1.StartAgent, seatDir string) (string, []string, error)
	live          map[string]*managedAgent
	stopped       map[string]v1.StoppedAgent
	kept          map[string]bool
}

// New constructs a Runner using sandbox.New() unless overridden in Options.
func New(opts Options) (*Runner, error) {
	if opts.Config == nil {
		return nil, errors.New("harness config is required")
	}
	launcher := opts.Launcher
	if launcher == nil {
		launcher = sandbox.New()
	}
	resolve := opts.ResolveProgram
	if resolve == nil {
		resolve = defaultResolveProgram
		if opts.Manager == nil {
			manager, err := NewManager(opts.Config.Root, ManagerOptions{Versions: opts.Config.Harnesses.Versions, GitHubToken: os.Getenv("GITHUB_TOKEN")})
			if err != nil {
				return nil, err
			}
			opts.Manager = manager
		}
	} else {
		opts.Manager = nil
	}
	version := opts.DaemonVersion
	if version == "" {
		version = v1.Version
	}
	return &Runner{
		cfg:           opts.Config,
		launcher:      launcher,
		paseo:         opts.Paseo,
		bridgeURL:     opts.BridgeURL,
		daemonVersion: version,
		resolve:       resolve,
		manager:       opts.Manager,
		live:          map[string]*managedAgent{},
		stopped:       map[string]v1.StoppedAgent{},
		kept:          map[string]bool{},
	}, nil
}

// SetBridgeURL updates the local CLI bridge URL passed to launched agents.
func (r *Runner) SetBridgeURL(url string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bridgeURL = url
}

// UpdateConfig replaces the proxy.toml snapshot used to construct sandbox policies.
func (r *Runner) UpdateConfig(cfg *config.Config) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg = cfg
}

// SeatsDir returns <root>/state/seats.
func (r *Runner) SeatsDir() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return filepath.Join(r.cfg.Root, "state", "seats")
}

// Handle dispatches a protocol v1 HarnessRequest.
func (r *Runner) Handle(ctx context.Context, req v1.HarnessRequest) v1.HarnessResponse {
	r.mu.Lock()
	mode := r.cfg.HarnessMode
	paseo := r.paseo
	r.mu.Unlock()

	if mode == "paseo" {
		if paseo == nil {
			return v1.HarnessResponse{Error: "harness_mode is paseo, but no Paseo driver is configured"}
		}
		return paseo.Handle(ctx, req)
	}

	switch req.Method {
	case "start":
		id, err := r.Start(ctx, req)
		if err != nil {
			return v1.HarnessResponse{Error: err.Error()}
		}
		return v1.HarnessResponse{AgentID: id}
	case "prompt":
		if err := r.Prompt(ctx, req.AgentID, req.Prompt, req.Delivery); err != nil {
			return v1.HarnessResponse{Error: err.Error()}
		}
		return v1.HarnessResponse{}
	case "compact":
		if err := r.Compact(ctx, req.AgentID); err != nil {
			return v1.HarnessResponse{Error: err.Error()}
		}
		return v1.HarnessResponse{}
	case "close":
		if err := r.Close(ctx, req.AgentID, req.Cwd); err != nil {
			return v1.HarnessResponse{Error: err.Error()}
		}
		return v1.HarnessResponse{}
	case "list":
		return v1.HarnessResponse{Live: r.List(ctx)}
	case "stopped":
		return v1.HarnessResponse{Stopped: r.Stopped(ctx)}
	case "kept_folders":
		return v1.HarnessResponse{Folders: r.KeptFolders(ctx)}
	case "archive_workspaces":
		if err := r.ArchiveWorkspaces(ctx, req.Cwd); err != nil {
			return v1.HarnessResponse{Error: err.Error()}
		}
		return v1.HarnessResponse{}
	case "import":
		id, err := r.Import(ctx, req)
		if err != nil {
			return v1.HarnessResponse{Error: err.Error()}
		}
		return v1.HarnessResponse{AgentID: id}
	case "daemon_version":
		return v1.HarnessResponse{DaemonVersion: r.daemonVersion}
	default:
		return v1.HarnessResponse{Error: fmt.Sprintf("unknown harness method %q", req.Method)}
	}
}

// Start writes the seat bundle into <root>/state/seats/<seat>/ and spawns the
// harness inside internal/sandbox without inheriting the host environment.
func (r *Runner) Start(ctx context.Context, req v1.HarnessRequest) (string, error) {
	if req.Start == nil {
		return "", errors.New("start request is missing start parameters")
	}
	harnessName := normalizeHarness(req.Start.Harness)
	if !isSupportedHarness(harnessName) {
		return "", fmt.Errorf("unsupported harness %q (use claude, agy, pi, or vibe)", req.Start.Harness)
	}
	r.mu.Lock()
	cfg := r.cfg
	bridgeURL := r.bridgeURL
	r.mu.Unlock()

	seatName := fmt.Sprintf("session-%d", req.SessionID)
	if req.SessionID <= 0 {
		seatName = "session-" + strings.ToLower(rand.Text()[:12])
	}
	seatDir, err := r.PrepareSeat(seatName, req.Seat)
	if err != nil {
		return "", err
	}
	workDir := r.resolveWorkDir(cfg, req.Start.Project, req.Start.Cwd, seatDir)
	policy := r.BuildPolicy(cfg, req.Start.Project, workDir, seatDir, req.SessionID, bridgeURL)

	program, args, err := r.resolve(req.Start, seatDir)
	if err != nil {
		return "", err
	}
	if r.manager != nil {
		program, err = r.manager.Ensure(ctx, harnessName)
		if err != nil {
			return "", err
		}
	}
	cmd, err := r.launcher.Command(ctx, policy, program, args)
	if err != nil {
		return "", err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		closeExtraFiles(cmd)
		return "", err
	}
	transcriptRel := "transcript.log"
	transcriptPath := filepath.Join(seatDir, transcriptRel)
	logFile, err := os.OpenFile(transcriptPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		stdin.Close()
		closeExtraFiles(cmd)
		return "", err
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	if err := cmd.Start(); err != nil {
		stdin.Close()
		logFile.Close()
		closeExtraFiles(cmd)
		return "", err
	}
	// Close macOS Seatbelt profile fd immediately after Start.
	closeExtraFiles(cmd)

	agentID := "agent-" + strings.ToLower(rand.Text()[:16])
	if req.SessionID > 0 {
		agentID = fmt.Sprintf("agent-%d-%s", req.SessionID, strings.ToLower(rand.Text()[:6]))
	}
	m := &managedAgent{
		id:         agentID,
		sessionID:  req.SessionID,
		title:      req.Start.Title,
		provider:   req.Start.Provider,
		harness:    harnessName,
		project:    req.Start.Project,
		seatDir:    seatDir,
		workDir:    workDir,
		transcript: filepath.Join(seatName, transcriptRel),
		status:     "working",
		cmd:        cmd,
		stdin:      stdin,
		logFile:    logFile,
		done:       make(chan struct{}),
	}
	r.mu.Lock()
	r.live[agentID] = m
	r.kept[seatDir] = true
	r.mu.Unlock()

	if req.Start.Prompt != "" {
		_, _ = io.WriteString(stdin, req.Start.Prompt+"\n")
	}

	go func() {
		waitErr := cmd.Wait()
		stdin.Close()
		logFile.Close()
		r.mu.Lock()
		delete(r.live, agentID)
		st := v1.StoppedAgent{
			ID:    agentID,
			Title: m.title,
		}
		if waitErr != nil {
			st.Failed = true
			st.Error = waitErr.Error()
			m.failed = true
			m.errText = waitErr.Error()
		}
		r.stopped[agentID] = st
		r.mu.Unlock()
		close(m.done)
	}()

	return agentID, nil
}

// Prompt sends text to a running agent's stdin.
func (r *Runner) Prompt(_ context.Context, agentID, text, delivery string) error {
	r.mu.Lock()
	m, ok := r.live[agentID]
	r.mu.Unlock()
	if !ok {
		return fmt.Errorf("agent %q is not running", agentID)
	}
	_ = delivery
	if _, err := io.WriteString(m.stdin, text+"\n"); err != nil {
		return fmt.Errorf("send prompt to %s: %w", agentID, err)
	}
	return nil
}

// Compact asks a running agent to compact its session context.
func (r *Runner) Compact(ctx context.Context, agentID string) error {
	return r.Prompt(ctx, agentID, "/compact", "turn")
}

// Close terminates a running agent gracefully and waits briefly for exit.
func (r *Runner) Close(_ context.Context, agentID, _ string) error {
	r.mu.Lock()
	m, ok := r.live[agentID]
	r.mu.Unlock()
	if !ok {
		return nil
	}
	_ = m.stdin.Close()
	if m.cmd.Process != nil {
		_ = m.cmd.Process.Signal(os.Interrupt)
	}
	select {
	case <-m.done:
		return nil
	case <-time.After(3 * time.Second):
	}
	if m.cmd.Process != nil {
		_ = m.cmd.Process.Kill()
	}
	<-m.done
	return nil
}

// Pause stops a running agent process immediately (used on disconnect).
func (r *Runner) Pause(agentID string) error {
	r.mu.Lock()
	m, ok := r.live[agentID]
	r.mu.Unlock()
	if !ok {
		return nil
	}
	if m.cmd.Process == nil {
		return errors.New("agent process missing")
	}
	if err := pauseProcess(m.cmd.Process); err != nil {
		return err
	}
	r.mu.Lock()
	m.status = "paused"
	r.mu.Unlock()
	return nil
}

// Resume continues a previously paused agent process after ownership is confirmed.
func (r *Runner) Resume(agentID string) error {
	r.mu.Lock()
	m, ok := r.live[agentID]
	r.mu.Unlock()
	if !ok {
		return fmt.Errorf("agent %q is not running", agentID)
	}
	if m.cmd.Process == nil {
		return errors.New("agent process missing")
	}
	if err := resumeProcess(m.cmd.Process); err != nil {
		return err
	}
	r.mu.Lock()
	m.status = "working"
	r.mu.Unlock()
	return nil
}

// List returns currently running agents.
func (r *Runner) List(_ context.Context) []v1.LiveAgent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]v1.LiveAgent, 0, len(r.live))
	for _, m := range r.live {
		out = append(out, v1.LiveAgent{ID: m.id, Title: m.title, Status: m.status})
	}
	return out
}

// Stopped returns exited agents observed by this runner.
func (r *Runner) Stopped(_ context.Context) []v1.StoppedAgent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]v1.StoppedAgent, 0, len(r.stopped))
	for _, st := range r.stopped {
		out = append(out, st)
	}
	return out
}

// KeptFolders returns seat folders retained on disk.
func (r *Runner) KeptFolders(_ context.Context) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.kept))
	for dir := range r.kept {
		out = append(out, dir)
	}
	slices.Sort(out)
	return out
}

// ArchiveWorkspaces moves a seat folder under <root>/state/archive/ if it lives inside state/seats/.
func (r *Runner) ArchiveWorkspaces(_ context.Context, cwd string) error {
	if cwd == "" {
		return nil
	}
	r.mu.Lock()
	root := r.cfg.Root
	r.mu.Unlock()
	seats := filepath.Join(root, "state", "seats")
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(seats, abs)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return fmt.Errorf("refusing to archive path outside seats directory: %q", cwd)
	}
	archiveDir := filepath.Join(root, "state", "archive")
	if err := os.MkdirAll(archiveDir, 0o700); err != nil {
		return err
	}
	dest := filepath.Join(archiveDir, fmt.Sprintf("%s-%d", filepath.Base(abs), time.Now().UnixNano()))
	if err := os.Rename(abs, dest); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	r.mu.Lock()
	delete(r.kept, abs)
	r.mu.Unlock()
	return nil
}

// Import imports a transcript into a dedicated seat folder under <root>/state/seats/.
func (r *Runner) Import(_ context.Context, req v1.HarnessRequest) (string, error) {
	seatName := fmt.Sprintf("session-%d", req.SessionID)
	if req.SessionID <= 0 {
		seatName = "import-" + strings.ToLower(rand.Text()[:12])
	}
	seatDir, err := r.PrepareSeat(seatName, nil)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(seatDir, "transcript.log"), []byte(req.Transcript), 0o600); err != nil {
		return "", err
	}
	agentID := fmt.Sprintf("imported-%d-%s", req.SessionID, strings.ToLower(rand.Text()[:6]))
	r.mu.Lock()
	r.kept[seatDir] = true
	r.stopped[agentID] = v1.StoppedAgent{ID: agentID, Title: req.Title}
	r.mu.Unlock()
	return agentID, nil
}

// ActiveSessionRefs returns live session/agent pairs for Hello.
func (r *Runner) ActiveSessionRefs() []v1.SessionRef {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]v1.SessionRef, 0, len(r.live))
	for _, m := range r.live {
		if m.sessionID > 0 {
			out = append(out, v1.SessionRef{SessionID: m.sessionID, AgentID: m.id})
		}
	}
	return out
}

// TranscriptPath resolves a session/agent ID to its transcript path relative to SeatsDir.
func (r *Runner) TranscriptPath(sessionID int64, agentID string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m, ok := r.live[agentID]; ok {
		return m.transcript, nil
	}
	if sessionID > 0 {
		return filepath.Join(fmt.Sprintf("session-%d", sessionID), "transcript.log"), nil
	}
	return "", fmt.Errorf("no transcript for session %d agent %q", sessionID, agentID)
}

// PrepareSeat creates <root>/state/seats/<seatName>/ (mode 0700) and writes all
// files in bundle strictly inside that directory using os.OpenRoot.
func (r *Runner) PrepareSeat(seatName string, bundle *v1.SeatBundle) (string, error) {
	if !safeSeatName.MatchString(seatName) {
		return "", fmt.Errorf("invalid seat name %q", seatName)
	}
	r.mu.Lock()
	seatsBase := filepath.Join(r.cfg.Root, "state", "seats")
	r.mu.Unlock()

	seatDir := filepath.Join(seatsBase, seatName)
	if err := os.MkdirAll(seatDir, 0o700); err != nil {
		return "", err
	}
	if bundle == nil {
		return seatDir, nil
	}
	root, err := os.OpenRoot(seatDir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	for _, group := range []map[string][]byte{bundle.Files, bundle.Skills, bundle.ReaderFiles} {
		for rel, content := range group {
			clean, err := validateSeatPath(rel)
			if err != nil {
				return "", err
			}
			if err := ensureParentDirsNoSymlink(root, clean); err != nil {
				return "", err
			}
			if err := rootMkdirAll(root, filepath.Dir(clean), 0o700); err != nil {
				return "", err
			}
			if info, err := root.Lstat(clean); err == nil && !info.Mode().IsRegular() {
				return "", fmt.Errorf("refusing non-regular seat path %q", clean)
			}
			if err := rootWriteFile(root, clean, content, 0o600); err != nil {
				return "", err
			}
		}
	}
	return seatDir, nil
}

// BuildPolicy constructs a sandbox.Policy with explicit minimal environment (no host inheritance).
func (r *Runner) BuildPolicy(cfg *config.Config, project, workDir, seatDir string, sessionID int64, bridgeURL string) sandbox.Policy {
	policy := sandbox.PolicyFor(cfg, project)
	policy.WorkFolder = workDir
	policy.SeatFolder = seatDir
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + seatDir,
		"TERM=" + termOrDefault(),
		"CONTINUUM_ROOT=" + cfg.Root,
	}
	if bridgeURL != "" {
		env = append(env, "CONTINUUM_URL="+bridgeURL)
	}
	if sessionID > 0 {
		env = append(env, fmt.Sprintf("CONTINUUM_SESSION=%d", sessionID))
	}
	secretPath := filepath.Join(seatDir, "session.secret")
	if _, err := os.Stat(secretPath); err == nil {
		env = append(env, "CONTINUUM_SECRET_FILE="+secretPath)
	}
	policy.Env = append(env, RuntimeEnv(cfg.Root)...)
	return policy
}

func (r *Runner) resolveWorkDir(cfg *config.Config, project, requested, seatDir string) string {
	if project != "" {
		if p, ok := cfg.Projects[project]; ok && p.CheckoutPath != "" {
			if abs, err := filepath.Abs(p.CheckoutPath); err == nil {
				return abs
			}
		}
	}
	if requested != "" && filepath.IsAbs(requested) {
		return requested
	}
	return seatDir
}

func defaultResolveProgram(start *v1.StartAgent, seatDir string) (string, []string, error) {
	harnessName := normalizeHarness(start.Harness)
	var args []string
	switch harnessName {
	case "claude":
		if start.Model != "" {
			args = append(args, "--model", start.Model)
		}
		if start.SystemPrompt != nil && *start.SystemPrompt != "" {
			args = append(args, "--append-system-prompt", *start.SystemPrompt)
		}
	case "agy":
		if start.Model != "" {
			args = append(args, "--model", start.Model)
		}
	case "pi":
		if start.Model != "" {
			args = append(args, "--model", start.Model)
		}
		sysFile := filepath.Join(seatDir, "pi-system.md")
		if _, err := os.Stat(sysFile); err == nil {
			args = append(args, "--system-prompt-file", sysFile)
		}
	case "vibe":
		if start.Model != "" {
			args = append(args, "--model", start.Model)
		}
	default:
		return "", nil, fmt.Errorf("unsupported harness %q", start.Harness)
	}
	return harnessName, args, nil
}

func normalizeHarness(h string) string {
	switch strings.ToLower(strings.TrimSpace(h)) {
	case "claude", "claude-code", "claudecode":
		return "claude"
	case "agy":
		return "agy"
	case "pi":
		return "pi"
	case "vibe":
		return "vibe"
	default:
		return strings.ToLower(strings.TrimSpace(h))
	}
}

func isSupportedHarness(h string) bool {
	switch h {
	case "claude", "agy", "pi", "vibe":
		return true
	default:
		return false
	}
}

func validateSeatPath(p string) (string, error) {
	if p == "" || filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("seat path must be relative: %q", p)
	}
	slash := filepath.ToSlash(p)
	if strings.HasPrefix(slash, "/") || slices.Contains(strings.Split(slash, "/"), "..") {
		return "", fmt.Errorf("seat path escapes seat directory: %q", p)
	}
	clean := filepath.Clean(p)
	if !filepath.IsLocal(clean) || clean == "." {
		return "", fmt.Errorf("invalid seat path %q", p)
	}
	return clean, nil
}

func ensureParentDirsNoSymlink(root *os.Root, clean string) error {
	for dir := filepath.Dir(clean); dir != "."; dir = filepath.Dir(dir) {
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("seat path component is not a directory: %s", dir)
		}
	}
	return nil
}

func rootMkdirAll(root *os.Root, rel string, perm fs.FileMode) error {
	rel = filepath.Clean(rel)
	if rel == "." || rel == "" {
		return nil
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	cur := ""
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if cur == "" {
			cur = part
		} else {
			cur = filepath.Join(cur, part)
		}
		if err := root.Mkdir(cur, perm); err != nil && !errors.Is(err, os.ErrExist) {
			if info, statErr := root.Lstat(cur); statErr == nil && info.IsDir() {
				continue
			}
			return err
		}
	}
	return nil
}

func rootWriteFile(root *os.Root, rel string, data []byte, perm fs.FileMode) error {
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	return errors.Join(writeErr, f.Close())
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
