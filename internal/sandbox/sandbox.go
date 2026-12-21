// Package sandbox uses the same resolved grants for launch and inspection.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/walzen-group/continuum-proxy/internal/config"
	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

type Policy struct {
	Root        string   `json:"root"`
	MachineName string   `json:"machine_name,omitempty"`
	Project     string   `json:"project,omitempty"`
	WorkFolder  string   `json:"work_folder,omitempty"`
	SeatFolder  string   `json:"seat_folder,omitempty"`
	ReadPaths   []string `json:"read_paths,omitempty"`
	WritePaths  []string `json:"write_paths,omitempty"`
	DenyRead    []string `json:"deny_read,omitempty"`
	Env         []string `json:"env,omitempty"`
}

func PolicyFor(c *config.Config, project string) Policy {
	pc := c.Projects[project]
	p := Policy{Root: c.Root, MachineName: c.MachineName, Project: project,
		ReadPaths:  slices.Concat(c.Sandbox.ReadPaths, pc.ReadPaths),
		WritePaths: slices.Concat(c.Sandbox.WritePaths, pc.WritePaths)}
	if key := c.MTLS.KeyFile; key != "" {
		if !filepath.IsAbs(key) {
			key = filepath.Join(c.Root, key)
		}
		p.DenyRead = []string{key}
	}
	return p
}

type Launcher interface {
	Check() error
	// The caller closes cmd.ExtraFiles after Start (the macOS profile).
	Command(context.Context, Policy, string, []string) (*exec.Cmd, error)
}

func New() Launcher { return ForOS(runtime.GOOS) }
func ForOS(platform string) Launcher {
	switch platform {
	case "linux":
		return linux{}
	case "darwin":
		return darwin{}
	default:
		return unsupported(platform)
	}
}

type DenialReport struct {
	v1.CheckPathResponse
	Machine string
	Op      string
	Path    string
}

// Resolve the nearest existing ancestor for a new file. Never clean away
// ".." across a symlink or mistake a dangling link for a missing leaf.
func resolve(path string) (string, error) {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) || slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "..") {
		return "", fmt.Errorf("expected an absolute path without ..: %q", path)
	}
	path = filepath.Clean(path)
	var tail []string
	for {
		_, err := os.Lstat(path)
		if err == nil {
			base, err := filepath.EvalSymlinks(path)
			if err != nil {
				return "", err
			}
			slices.Reverse(tail)
			return filepath.Join(append([]string{base}, tail...)...), nil
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(path) == path {
			return "", err
		}
		tail = append(tail, filepath.Base(path))
		path = filepath.Dir(path)
	}
}

func within(path, parent string) bool {
	if parent == "" {
		return false
	}
	rel, err := filepath.Rel(parent, path)
	return err == nil && filepath.IsLocal(rel)
}

type rules struct {
	root, seat, seats     string
	reads, writes, hidden []string
}

func resolveAll(paths []string) ([]string, error) {
	var out []string
	for _, path := range paths {
		value, err := resolve(path)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	return out, nil
}

func compile(p Policy) (rules, error) {
	var r rules
	root, err := resolve(p.Root)
	if err != nil {
		return r, err
	}
	if filepath.Dir(root) == root {
		return r, errors.New("the proxy root cannot be the filesystem root")
	}
	r.root = root
	r.seats = filepath.Join(root, "state", "seats")
	// A workspace or seat under the root cannot redirect its implicit
	// write grant outside the root via a link planted by an earlier run.
	for _, folder := range []string{p.WorkFolder, p.SeatFolder} {
		if folder != "" && within(folder, p.Root) {
			rel, err := filepath.Rel(p.Root, folder)
			if err != nil {
				return r, err
			}
			actual, err := resolve(folder)
			if err != nil {
				return r, err
			}
			if actual != filepath.Join(root, rel) {
				return r, fmt.Errorf("refusing a linked workspace or seat: %s", folder)
			}
		}
	}
	writes := slices.Clone(p.WritePaths)
	if p.WorkFolder != "" {
		writes = append(writes, p.WorkFolder)
	}
	if p.SeatFolder != "" {
		r.seat, err = resolve(p.SeatFolder)
		if err != nil {
			return r, err
		}
		writes = append(writes, r.seat)
	}
	r.writes, err = resolveAll(writes)
	if err != nil {
		return r, err
	}
	r.reads, err = resolveAll(append([]string{root}, p.ReadPaths...))
	if err != nil {
		return r, err
	}
	hidden := slices.Clone(p.DenyRead)
	for _, name := range []string{"secrets", ".ssh", "state/proxy", "proxy.toml"} {
		hidden = append(hidden, filepath.Join(root, name))
	}
	r.hidden, err = resolveAll(hidden)
	if err != nil {
		return r, err
	}
	for _, path := range r.writes {
		if r.blocked(path) != "" || r.protected(path) {
			return r, fmt.Errorf("write grant overlaps protected proxy files: %s", path)
		}
	}
	return r, nil
}

func (r rules) protected(path string) bool {
	if within(r.root, path) || within(r.seats, path) {
		return true
	}
	for _, dir := range r.hidden {
		if within(dir, path) {
			return true
		}
	}
	for _, name := range []string{"versions", "current", ".nix-profile", "harnesses"} {
		dir := filepath.Join(r.root, name)
		if within(path, dir) || within(dir, path) {
			return true
		}
	}
	return false
}

func (r rules) blocked(path string) string {
	if within(path, r.seats) && !within(path, r.seat) {
		return r.seats
	}
	for _, dir := range r.hidden {
		if within(path, dir) {
			return dir
		}
	}
	return ""
}

func InspectDenial(p Policy, daemonDeny []string, op, target string) DenialReport {
	path := filepath.Join(p.Root, "proxy.toml")
	if p.MachineName == "" {
		if c, err := config.Load(path); err == nil {
			p.MachineName = c.MachineName
		}
	}
	d := DenialReport{Machine: p.MachineName, Op: op, Path: target}
	deny := func(source, rule string) DenialReport {
		d.BlockingSource = source
		d.BlockingRule = rule
		return d
	}
	resolved, err := resolve(target)
	if err != nil {
		return deny("path", err.Error())
	}
	d.Path = resolved
	for _, rule := range daemonDeny {
		dir, err := resolve(rule)
		if err != nil || within(resolved, dir) {
			return deny("daemon", rule)
		}
	}
	r, err := compile(p)
	if err != nil {
		return deny("proxy.toml", err.Error())
	}
	if rule := r.blocked(resolved); rule != "" {
		return deny("sandbox", rule)
	}
	if op != "read" && op != "write" {
		return deny("sandbox", "unknown operation: "+op)
	}
	if op == "write" && r.protected(resolved) {
		return deny("sandbox", "protected proxy files")
	}
	covers := func(dir string) bool { return within(resolved, dir) }
	if slices.ContainsFunc(r.writes, covers) || op == "read" && slices.ContainsFunc(r.reads, covers) {
		d.Allowed = true
		return d
	}
	rule := "not in " + op + "_paths"
	d.ProposedTOMLEdit, err = config.ProposeEdit(path, p.Project, op, resolved)
	if err != nil {
		rule += ": " + err.Error()
	}
	return deny("proxy.toml", rule)
}

func command(ctx context.Context, p Policy, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	// An absent environment must not expose the supervisor's credentials.
	cmd.Env = append([]string{}, p.Env...)
	cmd.Dir = p.Root
	if p.WorkFolder != "" {
		cmd.Dir = p.WorkFolder
	}
	return cmd
}
