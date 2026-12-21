package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/walzen-group/continuum-proxy/wrappers"
)

type ManagerOptions struct {
	HTTPClient                                      *http.Client
	OS, Arch                                        string
	ClaudeBaseURL, GitHubAPIBaseURL, NPMRegistryURL string
	GitHubToken, HooksDir                           string
	Versions                                        map[string]string
	NPMInstall                                      func(ctx context.Context, stageDir, pkgSpec string) error
}

type InstalledHarness struct {
	Name, Version, BinaryPath, WrapperPath, SourceURL, SHA256, Platform string
	InstalledAt, UpdatedAt                                              time.Time
}
type UpdateResult struct {
	Name, PreviousVersion, Version, BinaryPath string
	Changed                                    bool
	Error                                      string
}
type HarnessStatus struct {
	Name                string
	Installed           bool
	Version, BinaryPath string
	UpdatedAt           time.Time
}

type Manager struct {
	root  string
	opts  ManagerOptions
	locks map[string]*sync.Mutex
}

func Names() []string { return []string{"claude", "agy", "pi", "vibe"} }

func NewManager(root string, opts ManagerOptions) (*Manager, error) {
	if !filepath.IsAbs(root) || filepath.Dir(filepath.Clean(root)) == filepath.Clean(root) {
		return nil, fmt.Errorf("invalid harness root %q", root)
	}
	if opts.OS == "" {
		opts.OS = runtime.GOOS
	}
	if opts.Arch == "" {
		opts.Arch = runtime.GOARCH
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 5 * time.Minute}
	}
	if opts.ClaudeBaseURL == "" {
		opts.ClaudeBaseURL = "https://downloads.claude.ai/claude-code-releases"
	}
	if opts.GitHubAPIBaseURL == "" {
		opts.GitHubAPIBaseURL = "https://api.github.com"
	}
	if opts.NPMRegistryURL == "" {
		opts.NPMRegistryURL = "https://registry.npmjs.org"
	}
	m := &Manager{root: root, opts: opts, locks: make(map[string]*sync.Mutex)}
	for _, name := range Names() {
		m.locks[name] = new(sync.Mutex)
	}
	return m, nil
}

func (m *Manager) dir(name string) string     { return filepath.Join(m.root, "harnesses", name) }
func (m *Manager) wrapper(name string) string { return filepath.Join(m.dir("bin"), name) }
func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}

// state.json follows current, so readers never see metadata from a failed upgrade.
func (m *Manager) installed(name string) (InstalledHarness, error) {
	var h InstalledHarness
	data, err := os.ReadFile(filepath.Join(m.dir(name), "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		return h, err
	}
	if err = json.Unmarshal(data, &h); err != nil {
		return h, err
	}
	if !executable(filepath.Join(m.dir(name), "current", "bin", name)) || !executable(m.wrapper(name)) {
		return InstalledHarness{}, nil
	}
	return h, nil
}

func (m *Manager) List() ([]HarnessStatus, error) {
	var result []HarnessStatus
	for _, name := range Names() {
		h, err := m.installed(name)
		if err != nil {
			return nil, err
		}
		result = append(result, HarnessStatus{Name: name, Installed: h.Version != "", Version: h.Version, BinaryPath: h.BinaryPath, UpdatedAt: h.UpdatedAt})
	}
	return result, nil
}

func (m *Manager) Ensure(ctx context.Context, name string) (string, error) {
	h, _, err := m.change(ctx, name, "", true)
	return h.WrapperPath, err
}
func (m *Manager) Install(ctx context.Context, name, version string) (InstalledHarness, error) {
	h, _, err := m.change(ctx, name, version, false)
	return h, err
}
func (m *Manager) Update(ctx context.Context, name, version string) (UpdateResult, error) {
	h, result, err := m.change(ctx, name, version, false)
	if err != nil {
		result.Error = err.Error()
	} else {
		result.Version = h.Version
		result.BinaryPath = h.BinaryPath
	}
	return result, err
}
func (m *Manager) UpdateInstalled(ctx context.Context) ([]UpdateResult, error) {
	statuses, err := m.List()
	if err != nil {
		return nil, err
	}
	var results []UpdateResult
	for _, status := range statuses {
		if status.Installed {
			res, e := m.Update(ctx, status.Name, "")
			results = append(results, res)
			err = errors.Join(err, e)
		}
	}
	return results, err
}

func (m *Manager) change(ctx context.Context, name, version string, reuse bool) (InstalledHarness, UpdateResult, error) {
	res := UpdateResult{Name: name}
	var zero InstalledHarness
	lock := m.locks[name]
	if lock == nil {
		return zero, res, fmt.Errorf("unsupported harness %q", name)
	}
	lock.Lock()
	defer lock.Unlock()
	prev, err := m.installed(name)
	if err != nil {
		return zero, res, err
	}
	res.PreviousVersion = prev.Version
	if reuse && prev.Version != "" {
		return prev, res, nil
	}
	if version == "" {
		version = m.opts.Versions[name]
	}
	if prev.Version != "" && strings.TrimPrefix(version, "v") == prev.Version {
		return prev, res, nil
	}
	src, err := m.resolveSource(ctx, name, version)
	if err != nil {
		return zero, res, fmt.Errorf("%s: %w", name, err)
	}
	if prev.Version == src.version {
		return prev, res, nil
	}
	h, err := m.activate(ctx, name, src, prev)
	if err != nil {
		return zero, res, fmt.Errorf("install %s %s: %w", name, src.version, err)
	}
	res.Changed = true
	return h, res, nil
}

func (m *Manager) activate(ctx context.Context, name string, src source, prev InstalledHarness) (InstalledHarness, error) {
	var h InstalledHarness
	dir := m.dir(name)
	versions := filepath.Join(dir, "versions")
	for _, d := range []string{m.dir("bin"), versions} {
		if err := os.MkdirAll(d, 0700); err != nil {
			return h, err
		}
	}
	// A CLI install and a scheduled update can run in separate processes.
	// Each gets private scratch space on the same filesystem as current.
	tmp, err := os.MkdirTemp(dir, ".install-")
	if err != nil {
		return h, err
	}
	defer os.RemoveAll(tmp)
	dest := filepath.Join(versions, src.version)
	binary := filepath.Join(dest, "bin", name)
	if !executable(binary) {
		stage := filepath.Join(tmp, src.version+".staging")
		if err = os.MkdirAll(filepath.Join(stage, "bin"), 0700); err != nil {
			return h, err
		}
		digest, err := m.fetch(ctx, name, src, stage, tmp)
		if err != nil {
			return h, err
		}
		if err = m.probe(ctx, filepath.Join(stage, "bin", name), tmp); err != nil {
			return h, err
		}
		now := time.Now().UTC()
		h = InstalledHarness{Name: name, Version: src.version, BinaryPath: binary, WrapperPath: m.wrapper(name), SourceURL: src.url, SHA256: digest, Platform: m.opts.OS + "/" + m.opts.Arch, InstalledAt: now, UpdatedAt: now}
		if prev.Version != "" {
			h.InstalledAt = prev.InstalledAt
		}
		b, err := json.Marshal(h)
		if err != nil {
			return h, err
		}
		if err = os.WriteFile(filepath.Join(stage, "state.json"), b, 0600); err != nil {
			return h, err
		}
		if err = os.Rename(stage, dest); err != nil && !executable(binary) {
			return h, err
		}
	} else if err = m.probe(ctx, binary, tmp); err != nil {
		return h, err
	}
	data, err := os.ReadFile(filepath.Join(dest, "state.json"))
	if err != nil {
		return h, err
	}
	if err = json.Unmarshal(data, &h); err != nil {
		return h, err
	}
	wrapper := filepath.Join(tmp, "wrapper")
	if err = os.WriteFile(wrapper, []byte(m.launcher(name)), 0755); err != nil {
		return h, err
	}
	if err = os.Rename(wrapper, m.wrapper(name)); err != nil {
		return h, err
	}
	for _, link := range []struct{ file, target string }{{"state.json", "current/state.json"}, {"current", "versions/" + src.version}} {
		path := filepath.Join(tmp, link.file)
		if err = os.Symlink(link.target, path); err != nil {
			return h, err
		}
		if err = os.Rename(path, filepath.Join(dir, link.file)); err != nil {
			return h, err
		}
	}
	return h, nil
}

func (m *Manager) probe(ctx context.Context, bin, tmp string) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Dir = tmp
	cmd.Env = append(RuntimeEnv(m.root), "HOME="+tmp, "PATH="+os.Getenv("PATH"), "DISABLE_AUTOUPDATER=1", "AGY_CLI_DISABLE_AUTO_UPDATE=1", "PI_SKIP_VERSION_CHECK=1", "PI_TELEMETRY=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s --version: %w: %.1024s", bin, err, out)
	}
	return nil
}

// RuntimeEnv supplies only tool runtime paths to a stripped agent environment.
func RuntimeEnv(root string) []string {
	profile := filepath.Join(root, ".nix-profile")
	if !executable(filepath.Join(profile, "bin", "bash")) {
		profile = "/run/current-system/sw"
	}
	var env []string
	for _, item := range []struct{ key, path string }{
		{"SHELL", "bin/bash"}, {"NIX_LD", "lib/continuum-ld.so"}, {"NIX_LD_LIBRARY_PATH", "lib"},
		{"SSL_CERT_FILE", "etc/ssl/certs/ca-bundle.crt"}, {"CONTINUUM_HOOKS", "share/continuum-proxy/hooks"},
	} {
		value := os.Getenv(item.key)
		if value == "" || item.key == "SHELL" {
			path := filepath.Join(profile, item.path)
			if _, err := os.Stat(path); err == nil {
				value = path
			}
		}
		if value != "" {
			env = append(env, item.key+"="+value)
		}
	}
	return env
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
func (m *Manager) launcher(name string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#!/bin/sh\nname=%s\nprogram=%s\n", name, quote(filepath.Join(m.dir(name), "current", "bin", name)))
	for _, v := range RuntimeEnv(m.root) {
		key, value, _ := strings.Cut(v, "=")
		fmt.Fprintf(&b, "export %s=%s\n", key, quote(value))
	}
	if m.opts.HooksDir != "" {
		fmt.Fprintf(&b, "export CONTINUUM_HOOKS=%s\n", quote(m.opts.HooksDir))
	}
	b.WriteString(wrappers.Harness)
	return b.String()
}
