package harnesses

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/store"
	"github.com/walzen-group/continuum-proxy/protocol"
)

var Names = []string{"agy", "claude-code", "pi", "vibe"}

func Binary(name string) string {
	switch name {
	case "claude-code":
		return "claude"
	case "agy", "pi", "vibe":
		return name
	}
	return ""
}

func Provider(name string) string {
	switch name {
	case "claude-code":
		return "claude"
	case "agy":
		return "antigravity"
	case "vibe":
		return "mistral-vibe"
	}
	return name
}

type Source struct {
	URL        string               `json:"url"`
	SHA256     string               `json:"sha256"`
	Path       string               `json:"path"`
	Transcript string               `json:"transcript"`
	Models     []protocol.ModelInfo `json:"models"`
	ACP        *Source              `json:"acp"`
}

type Manager struct {
	Root    string
	Sources map[string]Source
	mu      sync.Mutex
}

func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func (m *Manager) Find(name string) (string, error) {
	bin := Binary(name)
	if bin == "" {
		return "", fmt.Errorf("unknown harness %q", name)
	}
	return m.find(bin, m.Sources[name])
}

func (m *Manager) find(bin string, source Source) (string, error) {
	if path := source.Path; path != "" {
		return exec.LookPath(path)
	}
	path := filepath.Join(m.Root, "bin", exe(bin))
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	if source.URL != "" {
		return "", os.ErrNotExist
	}
	return exec.LookPath(bin)
}

func (m *Manager) Ensure(ctx context.Context, name string) (string, error) {
	bin := Binary(name)
	if bin == "" {
		return "", fmt.Errorf("unknown harness %q", name)
	}
	return m.ensure(ctx, bin, m.Sources[name])
}

func (m *Manager) Autonomous(ctx context.Context, name string, install bool) (string, error) {
	if name != "vibe" {
		if install {
			return m.Ensure(ctx, name)
		}
		return m.Find(name)
	}
	var source Source
	if acp := m.Sources[name].ACP; acp != nil {
		source = *acp
	}
	if install {
		return m.ensure(ctx, "vibe-acp", source)
	}
	return m.find("vibe-acp", source)
}

func (m *Manager) ensure(ctx context.Context, bin string, s Source) (string, error) {
	if s.URL == "" || s.Path != "" {
		return m.find(bin, s)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	path := filepath.Join(m.Root, "bin", exe(bin))
	if matches(path, s.SHA256) {
		return path, nil
	}
	return Install(ctx, m.Root, bin, s, func(ctx context.Context, path string) error { _, err := Version(ctx, path); return err })
}

func Version(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(string(b))
	if version == "" {
		return "", errors.New("empty version")
	}
	return version, nil
}

func matches(path, digest string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	hash := sha256.New()
	_, err = io.Copy(hash, f)
	return err == nil && strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), digest)
}

func Install(ctx context.Context, root, bin string, s Source, probe func(context.Context, string) error) (string, error) {
	digest, err := hex.DecodeString(s.SHA256)
	if err != nil || len(digest) != sha256.Size {
		return "", errors.New("missing or invalid SHA-256")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	dir := filepath.Join(root, "bin")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return "", err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", bin, res.Status)
	}
	f, err := os.CreateTemp(dir, exe("."+bin+"-*"))
	if err != nil {
		return "", err
	}
	path := f.Name()
	keep := false
	defer func() {
		if !keep {
			os.Remove(path)
		}
	}()
	if _, err = io.Copy(f, res.Body); err == nil {
		err = f.Chmod(0755)
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return "", err
	}
	if !matches(path, s.SHA256) {
		return "", errors.New("SHA-256 mismatch")
	}
	if err := probe(ctx, path); err != nil {
		return "", fmt.Errorf("%s probe failed, retaining previous binary: %w", bin, err)
	}
	dest := filepath.Join(dir, exe(bin))
	link := path
	if runtime.GOOS != "windows" {
		link = dest + "-" + rand.Text()
		if err := os.Symlink(filepath.Base(path), link); err != nil {
			return "", err
		}
		defer os.Remove(link)
	}
	if err := os.Rename(link, dest); err != nil {
		return "", err
	}
	keep = true
	return dest, store.Sync(dir)
}
