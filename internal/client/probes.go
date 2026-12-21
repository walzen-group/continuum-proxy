package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/pairing"
	"github.com/walzen-group/continuum-proxy/internal/sandbox"
	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

// Commit can be overridden at link time with -ldflags "-X .../client.Commit=<sha>".
var Commit string

// ProbeFunctions returns the sorted set of capabilities supported by this binary.
func ProbeFunctions() []string {
	fns := []string{
		"archive_workspaces",
		"attachment_transfer",
		"check_path",
		"cli_forward",
		"close",
		"compact",
		"daemon_version",
		"handoff_snapshot",
		"handoff_stage",
		"harness",
		"harness_install",
		"harness_update",
		"import",
		"interactive",
		"kept_folders",
		"list",
		"mcp",
		"probe",
		"prompt",
		"review_probe",
		"room_detach",
		"room_read",
		"room_snapshot",
		"start",
		"stopped",
		"transcript",
		"update_command",
	}
	slices.Sort(fns)
	return fns
}

// BuildCommit returns the embedded VCS revision (from -buildvcs=true) or Commit override.
func BuildCommit() string {
	if Commit != "" {
		return Commit
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && s.Value != "" {
				return s.Value
			}
		}
	}
	return "dev"
}

// BuildProbeReport returns this executable's current capability report.
func BuildProbeReport(root string) v1.ProbeReport {
	_ = root
	return v1.ProbeReport{
		Commit:             BuildCommit(),
		AvailableFunctions: ProbeFunctions(),
	}
}

// ReadSavedProbeReport reads <root>/state/proxy/probe-report.json written by the supervisor.
func ReadSavedProbeReport(root string) (v1.ProbeReport, bool) {
	r, _, ok := readSavedProbeReportRaw(root)
	return r, ok
}

func readSavedProbeReportRaw(root string) (v1.ProbeReport, []byte, bool) {
	var r v1.ProbeReport
	if root == "" {
		return r, nil, false
	}
	raw, err := os.ReadFile(filepath.Join(pairing.StateDir(root), "probe-report.json"))
	if err != nil {
		return r, nil, false
	}
	if json.Unmarshal(raw, &r) != nil {
		return r, nil, false
	}
	return r, raw, true
}

// ProbeLogins detects local subscription identities without exposing raw credentials.
// It reads <root>/state/proxy/logins.json if maintained locally, and otherwise checks
// known non-secret login markers for Claude Code, pi/OpenCode Go, agy, and vibe.
func ProbeLogins(_ context.Context, root string) []v1.ProviderLogin {
	if root != "" {
		if data, err := os.ReadFile(filepath.Join(pairing.StateDir(root), "logins.json")); err == nil {
			var parsed []v1.ProviderLogin
			if json.Unmarshal(data, &parsed) == nil {
				return parsed
			}
		}
	}
	home, _ := os.UserHomeDir()
	type spec struct {
		provider string
		label    string
		paths    []string
	}
	specs := []spec{
		{provider: "claude", label: "Claude Code", paths: []string{".claude/.credentials.json", ".claude.json"}},
		{provider: "pi", label: "pi / OpenCode Go", paths: []string{".local/share/opencode/auth.json", ".config/pi/auth.json", ".pi/auth.json"}},
		{provider: "agy", label: "agy", paths: []string{".gemini/antigravity-cli/credentials.json", ".config/agy/auth.json"}},
		{provider: "vibe", label: "vibe", paths: []string{".vibe/config.toml", ".config/vibe/auth.json"}},
	}
	out := make([]v1.ProviderLogin, 0, len(specs))
	for _, sp := range specs {
		login := v1.ProviderLogin{
			Provider:        sp.provider,
			AccountLabel:    sp.label,
			AvailableModels: []string{},
		}
		for _, rel := range sp.paths {
			if home == "" {
				break
			}
			full := filepath.Join(home, rel)
			info, err := os.Stat(full)
			if err == nil && !info.IsDir() && info.Size() > 0 {
				if acctID := deriveAccountID(sp.provider, full); acctID != "" {
					login.AccountID = acctID
					login.SignedIn = true
					break
				}
			}
		}
		out = append(out, login)
	}
	return out
}

// deriveAccountID extracts only non-secret identity metadata or a salted hash of
// the local login marker so raw tokens never leave the machine.
func deriveAccountID(provider, path string) string {
	data, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return ""
	}
	var meta struct {
		AccountID   string `json:"account_id"`
		AccountUUID string `json:"accountUuid"`
		Email       string `json:"email"`
		Sub         string `json:"sub"`
	}
	if json.Unmarshal(data, &meta) == nil {
		for _, candidate := range []string{meta.AccountID, meta.AccountUUID, meta.Sub, meta.Email} {
			if strings.TrimSpace(candidate) != "" {
				return provider + ":" + strings.TrimSpace(candidate)
			}
		}
	}
	sum := sha256.Sum256(append([]byte(provider+"\x00"), data...))
	return provider + ":" + hex.EncodeToString(sum[:8])
}

// TranscriptLookup resolves a session/agent pair to a transcript path relative to seatsDir.
type TranscriptLookup func(sessionID int64, agentID string) (string, error)

// ReadTranscript reads bytes starting at req.Offset from a transcript strictly inside seatsDir.
func ReadTranscript(_ context.Context, seatsDir string, req v1.TranscriptRequest, lookup TranscriptLookup) v1.TranscriptResponse {
	res := v1.TranscriptResponse{Offset: req.Offset}
	if req.Offset < 0 {
		res.Error = "negative transcript offset"
		return res
	}
	if lookup == nil {
		res.Error = "transcript lookup unavailable"
		return res
	}
	rel, err := lookup(req.SessionID, req.AgentID)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	cleanRel, err := validateRelativePath(rel)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	root, err := os.OpenRoot(seatsDir)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer root.Close()
	if err := ensureRegularNoSymlink(root, cleanRel); err != nil {
		res.Error = err.Error()
		return res
	}
	f, err := root.Open(cleanRel)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer f.Close()
	if req.Offset > 0 {
		if _, err := f.Seek(req.Offset, io.SeekStart); err != nil {
			res.Error = err.Error()
			return res
		}
	}
	content, err := io.ReadAll(io.LimitReader(f, 8<<20))
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.Content = content
	res.Offset = req.Offset + int64(len(content))
	return res
}

// CollectReviewProbe gathers Git diff, patch, history, AGENTS.md, and doc lines
// for req.Folder if it lies inside one of allowedRoots.
func CollectReviewProbe(ctx context.Context, req v1.ReviewProbeRequest, allowedRoots []string) v1.ReviewProbeResponse {
	res := v1.ReviewProbeResponse{
		Folder:      req.Folder,
		History:     []string{},
		Uncommitted: []string{},
		DocLines:    []string{},
	}
	folder, err := resolveAllowedDir(req.Folder, allowedRoots)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	git := func(args ...string) (string, error) {
		cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cmdCtx, "git", append([]string{"-C", folder}, args...)...)
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return strings.TrimRight(string(out), "\r\n"), nil
	}
	root, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.Root = root
	head, err := git("rev-parse", "HEAD")
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.Head = head
	if parent, err := git("rev-parse", "--verify", "HEAD^"); err == nil {
		res.Parent = parent
	}
	if hist, err := git("log", "--format=%H", "-n", "20"); err == nil && hist != "" {
		res.History = strings.Split(hist, "\n")
	}
	if status, err := git("status", "--porcelain=v1"); err == nil && status != "" {
		res.Uncommitted = strings.Split(status, "\n")
	}
	// Prefer uncommitted diff when present; otherwise compare HEAD against its parent.
	if diff, err := git("diff", "HEAD"); err == nil && diff != "" {
		res.Diff = diff
		res.Patch = diff
	} else if res.Parent != "" {
		if diff, err := git("diff", res.Parent, res.Head); err == nil {
			res.Diff = diff
		}
		if patch, err := git("show", "--format=", "--patch", res.Head); err == nil {
			res.Patch = patch
		}
	} else {
		if patch, err := git("show", "--format=", "--patch", res.Head); err == nil {
			res.Diff = patch
			res.Patch = patch
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, "AGENTS.md")); err == nil {
		res.Rules = strings.TrimSpace(string(data))
	}
	res.DocLines = collectDocLines(root, res.Uncommitted, res.Diff)
	return res
}

func collectDocLines(root string, uncommitted []string, diff string) []string {
	var lines []string
	seen := map[string]bool{}
	addDoc := func(rel string) {
		rel = strings.TrimSpace(rel)
		if !strings.HasSuffix(strings.ToLower(rel), ".md") || seen[rel] {
			return
		}
		seen[rel] = true
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(data), "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				lines = append(lines, trimmed)
				if len(lines) >= 200 {
					return
				}
			}
		}
	}
	for _, entry := range uncommitted {
		if len(entry) > 3 {
			addDoc(entry[3:])
		}
	}
	if len(lines) == 0 {
		for _, line := range strings.Split(diff, "\n") {
			if strings.HasPrefix(line, "+++ b/") {
				addDoc(strings.TrimPrefix(line, "+++ b/"))
			}
		}
	}
	if len(lines) == 0 {
		addDoc("AGENTS.md")
	}
	if lines == nil {
		return []string{}
	}
	return lines
}

// CheckPath evaluates sandbox access and returns the exact blocking rule and proposed TOML edit.
func CheckPath(policy sandbox.Policy, daemonDeny []string, req v1.CheckPathRequest) v1.CheckPathResponse {
	return sandbox.InspectDenial(policy, daemonDeny, req.Op, req.Path).CheckPathResponse
}

// AttachmentStore stores and retrieves named media attachments strictly inside <root>/state/attachments/.
type AttachmentStore struct {
	BaseDir string
}

// NewAttachmentStore creates an AttachmentStore under <root>/state/attachments.
func NewAttachmentStore(root string) *AttachmentStore {
	return &AttachmentStore{BaseDir: filepath.Join(root, "state", "attachments")}
}

// Handle processes an AttachmentTransfer in either "to_proxy" or "from_proxy" direction.
func (s *AttachmentStore) Handle(transfer v1.AttachmentTransfer) (v1.AttachmentTransfer, error) {
	switch transfer.Direction {
	case "to_proxy":
		if err := s.Save(transfer); err != nil {
			return v1.AttachmentTransfer{}, err
		}
		return v1.AttachmentTransfer{
			Room:      transfer.Room,
			Name:      transfer.Name,
			Direction: "to_proxy",
			SHA256:    transfer.SHA256,
		}, nil
	case "from_proxy":
		return s.Load(transfer.Room, transfer.Name)
	default:
		return v1.AttachmentTransfer{}, fmt.Errorf("unknown attachment direction %q", transfer.Direction)
	}
}

// Save verifies SHA-256 and writes the decoded attachment under <BaseDir>/<room>/<name>.
func (s *AttachmentStore) Save(t v1.AttachmentTransfer) error {
	room, name, err := validateAttachmentTarget(t.Room, t.Name)
	if err != nil {
		return err
	}
	raw, err := base64.StdEncoding.DecodeString(t.ContentBase64)
	if err != nil {
		return fmt.Errorf("decode attachment base64: %w", err)
	}
	sum := sha256.Sum256(raw)
	got := hex.EncodeToString(sum[:])
	if t.SHA256 == "" || !strings.EqualFold(got, t.SHA256) {
		return fmt.Errorf("attachment sha256 mismatch: expected %s, got %s", t.SHA256, got)
	}
	dir := filepath.Join(s.BaseDir, room)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if info, err := root.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular attachment path %q", name)
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(raw)
	return errors.Join(writeErr, f.Close())
}

// Load reads <BaseDir>/<room>/<name> and returns an AttachmentTransfer with SHA-256 and base64 content.
func (s *AttachmentStore) Load(room, name string) (v1.AttachmentTransfer, error) {
	room, name, err := validateAttachmentTarget(room, name)
	if err != nil {
		return v1.AttachmentTransfer{}, err
	}
	root, err := os.OpenRoot(filepath.Join(s.BaseDir, room))
	if err != nil {
		return v1.AttachmentTransfer{}, err
	}
	defer root.Close()
	if err := ensureRegularNoSymlink(root, name); err != nil {
		return v1.AttachmentTransfer{}, err
	}
	f, err := root.Open(name)
	if err != nil {
		return v1.AttachmentTransfer{}, err
	}
	raw, err := io.ReadAll(f)
	closeErr := f.Close()
	if err != nil {
		return v1.AttachmentTransfer{}, err
	}
	if closeErr != nil {
		return v1.AttachmentTransfer{}, closeErr
	}
	sum := sha256.Sum256(raw)
	return v1.AttachmentTransfer{
		Room:          room,
		Name:          name,
		Direction:     "from_proxy",
		SHA256:        hex.EncodeToString(sum[:]),
		ContentBase64: base64.StdEncoding.EncodeToString(raw),
	}, nil
}

func validateAttachmentTarget(room, name string) (string, string, error) {
	if err := validateSingleSegment(room, "room"); err != nil {
		return "", "", err
	}
	if err := validateSingleSegment(name, "attachment name"); err != nil {
		return "", "", err
	}
	return room, name, nil
}

func validateSingleSegment(s, label string) error {
	if s == "" || s == "." || s == ".." || strings.ContainsAny(s, `/\`) || strings.ContainsRune(s, 0) {
		return fmt.Errorf("invalid %s %q", label, s)
	}
	return nil
}

func validateRelativePath(p string) (string, error) {
	if p == "" || filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("expected relative path, got %q", p)
	}
	slash := filepath.ToSlash(p)
	if strings.HasPrefix(slash, "/") || slices.Contains(strings.Split(slash, "/"), "..") {
		return "", fmt.Errorf("path escapes root: %q", p)
	}
	clean := filepath.Clean(p)
	if !filepath.IsLocal(clean) {
		return "", fmt.Errorf("path escapes root: %q", p)
	}
	return clean, nil
}

func ensureRegularNoSymlink(root *os.Root, rel string) error {
	for dir := filepath.Dir(rel); dir != "."; dir = filepath.Dir(dir) {
		info, err := root.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("non-directory component: %s", dir)
		}
	}
	info, err := root.Lstat(rel)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("not a regular file: %s", rel)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink: %s", rel)
	}
	return nil
}

func resolveAllowedDir(folder string, allowedRoots []string) (string, error) {
	if folder == "" {
		return "", errors.New("folder is required")
	}
	abs, err := filepath.Abs(folder)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("not a directory: %s", folder)
	}
	for _, root := range allowedRoots {
		if root == "" {
			continue
		}
		rootAbs, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		rootResolved, err := filepath.EvalSymlinks(rootAbs)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(rootResolved, resolved)
		if err == nil && filepath.IsLocal(rel) {
			return resolved, nil
		}
	}
	return "", fmt.Errorf("folder %q is outside configured project checkouts", folder)
}
