package harness_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/walzen-group/continuum-proxy/internal/config"
	"github.com/walzen-group/continuum-proxy/internal/harness"
	"github.com/walzen-group/continuum-proxy/internal/interactive"
	"github.com/walzen-group/continuum-proxy/internal/sandbox"
	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

const script = "#!/bin/sh\ntest -d \"$HOME\" || exit 2\necho client\n"

func archive(t *testing.T, files ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	a := tar.NewWriter(z)
	for _, file := range files {
		if path, target, link := strings.Cut(file, " -> "); link {
			if err := a.WriteHeader(&tar.Header{Name: path, Typeflag: tar.TypeSymlink, Linkname: target}); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := a.WriteHeader(&tar.Header{Name: file, Mode: 0755, Size: int64(len(script))}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Write([]byte(script)); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func fixture(t *testing.T, root string) (*harness.Manager, *atomic.Int32) {
	t.Helper()
	calls := new(atomic.Int32)
	agy := archive(t, "antigravity")
	vibe := archive(t, "./vibe-acp", "./_internal/Python -> Python.framework/Versions/3.12/Python",
		"./_internal/Python.framework/Versions/3.12/Python")
	bad := archive(t, "antigravity", "../escape")
	var base string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		p := r.URL.Path
		// A release asset can be hosted elsewhere. Only API metadata
		// requests may carry the operator's GitHub authorization.
		want := ""
		if strings.HasPrefix(p, "/repos/") {
			want = "Bearer fixture"
		}
		if r.Header.Get("Authorization") != want {
			t.Errorf("wrong authorization scope at %s", p)
		}
		switch {
		case p == "/latest":
			io.WriteString(w, "1.0.0")
		case strings.HasSuffix(p, "/manifest.json"):
			body := script
			if strings.HasPrefix(p, "/3.") {
				body = "wrong"
			}
			if strings.HasPrefix(p, "/4.") {
				body = "#!/bin/sh\nexit 1\n"
			}
			fmt.Fprintf(w, `{"platforms":{"linux-x64":{"binary":"claude","checksum":"%x"}}}`, sha256.Sum256([]byte(body)))
		case p == "/4.0.0/linux-x64/claude":
			io.WriteString(w, "#!/bin/sh\nexit 1\n")
		case strings.HasSuffix(p, "/linux-x64/claude"):
			io.WriteString(w, script)
		case p == "/@earendil-works/pi-coding-agent/latest":
			io.WriteString(w, `{"version":"1.0.0"}`)
		case p == "/repos/google-antigravity/antigravity-cli/releases/latest":
			fmt.Fprintf(w, `{"tag_name":"1.0.0","assets":[{"name":"agy_cli_linux_x64.tar.gz","browser_download_url":"%s/agy","digest":"sha256:%x"}]}`, base, sha256.Sum256(agy))
		case p == "/repos/google-antigravity/antigravity-cli/releases/tags/2.0.0":
			fmt.Fprintf(w, `{"tag_name":"2.0.0","assets":[{"name":"agy_cli_linux_x64.tar.gz","browser_download_url":"%s/bad","digest":"sha256:%x"}]}`, base, sha256.Sum256(bad))
		case p == "/repos/google-antigravity/antigravity-cli/releases/tags/3.0.0":
			fmt.Fprintf(w, `{"tag_name":"3.0.0","assets":[{"name":"agy_cli_linux_x64.tar.gz","browser_download_url":"%s/agy","digest":"sha256:%x"}]}`, base, sha256.Sum256([]byte("different archive")))
		case p == "/repos/mistralai/mistral-vibe/releases/latest":
			fmt.Fprintf(w, `{"tag_name":"v1.0.0","assets":[{"name":"vibe-acp-linux-x86_64-1.0.0.tar.gz","browser_download_url":"%s/vibe","digest":"sha256:%x"}]}`, base, sha256.Sum256(vibe))
		case p == "/agy":
			w.Write(agy)
		case p == "/vibe":
			w.Write(vibe)
		case p == "/bad":
			w.Write(bad)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	base = server.URL
	m, err := harness.NewManager(root, harness.ManagerOptions{OS: "linux", Arch: "amd64", ClaudeBaseURL: base, GitHubAPIBaseURL: base, GitHubToken: "fixture", NPMRegistryURL: base,
		NPMInstall: func(_ context.Context, stage, spec string) error {
			if spec != "@earendil-works/pi-coding-agent@1.0.0" {
				return fmt.Errorf("wrong package: %s", spec)
			}
			dir := filepath.Join(stage, "node_modules/@earendil-works/pi-coding-agent/dist/bundle")
			if err := os.MkdirAll(dir, 0755); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, "cli.js"), []byte("console.log('client')"), 0644)
		}})
	if err != nil {
		t.Fatal(err)
	}
	return m, calls
}

// Each upstream layout must produce an executable wrapper, including Vibe's data.
func TestManagerInstallAllHarnesses(t *testing.T) {
	root := filepath.Join(t.TempDir(), "user's proxy")
	m, _ := fixture(t, root)
	for _, name := range []string{"claude", "agy", "pi", "vibe"} {
		item, err := m.Install(t.Context(), name, "")
		if err != nil {
			t.Fatal(name, err)
		}
		out, err := exec.Command(item.WrapperPath, "--version").CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "client" {
			t.Fatalf("%s: %s %v", name, out, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "harnesses/vibe/current/libexec/vibe-acp/_internal/Python")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Update(t.Context(), "agy", "2.0.0"); err == nil {
		t.Fatal("accepted traversal in archive")
	}
}

// A failed metadata request must tell an operator when GitHub permits a retry.
func TestManagerReportsGitHubQuota(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"message":"API rate limit exceeded"}`)
	}))
	defer server.Close()
	m, err := harness.NewManager(t.TempDir(), harness.ManagerOptions{GitHubAPIBaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Ensure(t.Context(), "agy")
	if err == nil || !strings.Contains(err.Error(), "API rate limit exceeded") || !strings.Contains(err.Error(), "3600") {
		t.Fatal(err)
	}
}

// Even a runnable archive must match the digest from the release API.
func TestManagerRejectsMismatchedReleaseDigest(t *testing.T) {
	root := t.TempDir()
	m, _ := fixture(t, root)
	if _, err := m.Install(t.Context(), "agy", "3.0.0"); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected a digest failure, got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "harnesses/agy/current")); !os.IsNotExist(err) {
		t.Fatal("published unverified client")
	}
}

// Concurrent first use downloads once; a second launch works offline.
func TestManagerEnsureOnDemandAndReuse(t *testing.T) {
	m, calls := fixture(t, t.TempDir())
	results := make(chan error, 8)
	for range cap(results) {
		go func() { _, err := m.Ensure(t.Context(), "claude"); results <- err }()
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Ensure(t.Context(), "claude"); err != nil || calls.Load() != 3 {
		t.Fatalf("requests=%d err=%v", calls.Load(), err)
	}
}

// A pinned GitHub release can stay current even if the API is offline.
func TestManagerUpdatePinnedVersionOffline(t *testing.T) {
	m, calls := fixture(t, t.TempDir())
	if _, err := m.Ensure(t.Context(), "vibe"); err != nil {
		t.Fatal(err)
	}
	before := calls.Load()
	result, err := m.Update(t.Context(), "vibe", "v1.0.0")
	if err != nil || result.Changed || result.Version != "1.0.0" || calls.Load() != before {
		t.Fatal(result, err, calls.Load())
	}
}

// Neither a corrupt download nor a failed smoke check may replace current.
func TestManagerUpdateAndRollbackOnFailure(t *testing.T) {
	root := t.TempDir()
	m, calls := fixture(t, root)
	if _, err := m.Ensure(t.Context(), "claude"); err != nil {
		t.Fatal(err)
	}
	result, err := m.Update(t.Context(), "claude", "2.0.0")
	if err != nil || !result.Changed || result.PreviousVersion != "1.0.0" {
		t.Fatal(result, err)
	}
	before := calls.Load()
	result, err = m.Update(t.Context(), "claude", "2.0.0")
	if err != nil || result.Changed || calls.Load() != before {
		t.Fatal(result, err)
	}
	for _, version := range []string{"3.0.0", "4.0.0", "../escape"} {
		if _, err := m.Update(t.Context(), "claude", version); err == nil {
			t.Fatalf("accepted %s", version)
		}
		target, err := os.Readlink(filepath.Join(root, "harnesses/claude/current"))
		if err != nil || target != "versions/2.0.0" {
			t.Fatal(target, err)
		}
	}
}

// An empty volume and unused clients must never cause background downloads.
func TestManagerUpdateInstalledSkipsUninstalled(t *testing.T) {
	m, calls := fixture(t, t.TempDir())
	if _, err := m.UpdateInstalled(t.Context()); err != nil || calls.Load() != 0 {
		t.Fatal(err, calls.Load())
	}
	if _, err := m.Ensure(t.Context(), "claude"); err != nil {
		t.Fatal(err)
	}
	res, err := m.UpdateInstalled(t.Context())
	if err != nil || len(res) != 1 || res[0].Name != "claude" || calls.Load() != 4 {
		t.Fatal(res, err, calls.Load())
	}
}

type localLauncher struct{}

func (localLauncher) Check() error { return nil }
func (localLauncher) Command(ctx context.Context, p sandbox.Policy, program string, args []string) (*exec.Cmd, error) {
	if program != filepath.Join(p.Root, "harnesses/bin/claude") {
		return nil, fmt.Errorf("wrong launcher %q", program)
	}
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = p.Env
	return cmd, nil
}

// Neither default launch path may depend on a client already on PATH.
func TestRunnerAndInteractiveEnsureOnDemand(t *testing.T) {
	for _, mode := range []string{"runner", "interactive"} {
		t.Run(mode, func(t *testing.T) {
			cfg := &config.Config{Root: t.TempDir()}
			m, _ := fixture(t, cfg.Root)
			if mode == "runner" {
				r, err := harness.New(harness.Options{Config: cfg, Manager: m, Launcher: localLauncher{}})
				if err != nil {
					t.Fatal(err)
				}
				id, err := r.Start(t.Context(), v1.HarnessRequest{SessionID: 11, Start: &v1.StartAgent{Harness: "claude"}})
				if err != nil {
					t.Fatal(err)
				}
				r.Close(t.Context(), id, "")
			} else {
				var out bytes.Buffer
				_, err := interactive.Run(t.Context(), interactive.Options{Config: cfg, Manager: m, Launcher: localLauncher{}, Cwd: cfg.Root, Harness: "claude", Mode: "room", Room: "studio", In: strings.NewReader(""), Out: &out, Err: &out})
				if err != nil || !strings.Contains(out.String(), "client") {
					t.Fatal(err, out.String())
				}
			}
		})
	}
}
