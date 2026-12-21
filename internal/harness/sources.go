package harness

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type source struct{ version, url, digest string }

var safeVersion = regexp.MustCompile(`^[0-9][0-9A-Za-z._+-]{0,79}$`)

const piPackage = "@earendil-works/pi-coding-agent"

func (m *Manager) get(ctx context.Context, url string, api bool) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if api && m.opts.GitHubToken != "" {
		req.Header.Set("Authorization", "Bearer "+m.opts.GitHubToken)
	}
	for attempt := 0; ; attempt++ {
		resp, err := m.opts.HTTPClient.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusOK {
			return resp.Body, nil
		}
		if !api {
			resp.Body.Close()
			return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
		}
		var info struct{ Message string }
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&info)
		resp.Body.Close()
		// Only retry when GitHub explicitly asks us to, and never wait
		// on a long quota reset while an interactive launch is pending.
		after := resp.Header.Get("Retry-After")
		seconds, _ := strconv.Atoi(after)
		if attempt == 0 && seconds > 0 && seconds <= 60 && (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(seconds) * time.Second):
				continue
			}
		}
		return nil, fmt.Errorf("GET %s: %s: %.300q (Retry-After=%q X-RateLimit-Reset=%q)", url, resp.Status, info.Message, after, resp.Header.Get("X-RateLimit-Reset"))
	}
}
func (m *Manager) metadata(ctx context.Context, url string, api bool, v any) error {
	body, err := m.get(ctx, url, api)
	if err != nil {
		return err
	}
	defer body.Close()
	return json.NewDecoder(io.LimitReader(body, 4<<20)).Decode(v)
}

func (m *Manager) resolveSource(ctx context.Context, name, version string) (source, error) {
	opts := m.opts
	if opts.OS != "linux" && opts.OS != "darwin" || opts.Arch != "amd64" && opts.Arch != "arm64" {
		return source{}, fmt.Errorf("unsupported platform %s/%s", opts.OS, opts.Arch)
	}
	version = strings.TrimPrefix(version, "v")
	if version == "latest" {
		version = ""
	}
	if version != "" && !safeVersion.MatchString(version) {
		return source{}, fmt.Errorf("invalid version %q", version)
	}
	if name == "claude" || name == "pi" {
		if version == "" {
			if name == "claude" {
				body, err := m.get(ctx, opts.ClaudeBaseURL+"/latest", false)
				if err != nil {
					return source{}, err
				}
				defer body.Close()
				data, err := io.ReadAll(io.LimitReader(body, 256))
				if err != nil {
					return source{}, err
				}
				version = strings.TrimSpace(string(data))
			} else {
				var pkg struct{ Version string }
				if err := m.metadata(ctx, opts.NPMRegistryURL+"/"+piPackage+"/latest", false, &pkg); err != nil {
					return source{}, err
				}
				version = pkg.Version
			}
		}
		if !safeVersion.MatchString(version) {
			return source{}, fmt.Errorf("invalid upstream version %q", version)
		}
		if name == "pi" {
			return source{version: version, url: opts.NPMRegistryURL + "/" + piPackage + "/" + version}, nil
		}
		return source{version: version, url: opts.ClaudeBaseURL + "/" + version}, nil
	}
	repo, tag := "google-antigravity/antigravity-cli", ""
	if name == "vibe" {
		repo, tag = "mistralai/mistral-vibe", "v"
	}
	endpoint := "latest"
	if version != "" {
		endpoint = "tags/" + tag + version
	}
	var release struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name, Digest string
			URL          string `json:"browser_download_url"`
		}
	}
	if err := m.metadata(ctx, opts.GitHubAPIBaseURL+"/repos/"+repo+"/releases/"+endpoint, true, &release); err != nil {
		return source{}, err
	}
	actual := strings.TrimPrefix(release.Tag, "v")
	if !safeVersion.MatchString(actual) || version != "" && actual != version {
		return source{}, fmt.Errorf("unexpected release %q", release.Tag)
	}
	platform := strings.Replace(opts.OS, "darwin", "mac", 1)
	arch := strings.Replace(opts.Arch, "amd64", "x64", 1)
	asset := "agy_cli_" + platform + "_" + arch + ".tar.gz"
	if name == "vibe" {
		arch = map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[opts.Arch]
		asset = "vibe-acp-" + opts.OS + "-" + arch + "-" + actual + ".tar.gz"
	}
	for _, a := range release.Assets {
		if a.Name == asset {
			if a.Digest != "" && (!strings.HasPrefix(a.Digest, "sha256:") || len(a.Digest) != 71) {
				return source{}, fmt.Errorf("invalid digest for %s", asset)
			}
			return source{actual, a.URL, strings.TrimPrefix(a.Digest, "sha256:")}, nil
		}
	}
	return source{}, fmt.Errorf("missing %s in release %s", asset, actual)
}

func (m *Manager) fetch(ctx context.Context, name string, src source, stage, tmp string) (string, error) {
	if name == "pi" {
		return m.npm(ctx, src, stage, tmp)
	}
	if name == "claude" {
		var manifest struct {
			Platforms map[string]struct{ Binary, Checksum string }
		}
		if err := m.metadata(ctx, src.url+"/manifest.json", false, &manifest); err != nil {
			return "", err
		}
		platform := m.opts.OS + "-" + strings.Replace(m.opts.Arch, "amd64", "x64", 1)
		entry := manifest.Platforms[platform]
		if entry.Binary != "claude" || len(entry.Checksum) != 64 {
			return "", fmt.Errorf("invalid Claude manifest for %s", platform)
		}
		src.url += "/" + platform + "/" + entry.Binary
		src.digest = entry.Checksum
	}
	body, err := m.get(ctx, src.url, false)
	if err != nil {
		return "", err
	}
	defer body.Close()
	path := filepath.Join(tmp, "download")
	file, err := os.Create(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	const limit = 768 << 20
	size, err := io.Copy(io.MultiWriter(hash, file), io.LimitReader(body, limit+1))
	if err != nil {
		return "", err
	}
	if size == 0 || size > limit {
		return "", fmt.Errorf("invalid download size %d", size)
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	if src.digest != "" && !strings.EqualFold(src.digest, digest) {
		return "", fmt.Errorf("SHA-256 mismatch for %s", src.url)
	}
	if name == "claude" {
		if err = file.Close(); err != nil {
			return "", err
		}
		if err = os.Chmod(path, 0755); err != nil {
			return "", err
		}
		return digest, os.Rename(path, filepath.Join(stage, "bin", "claude"))
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	return digest, unpackClient(file, stage, name)
}

func unpackClient(file io.Reader, stage, name string) error {
	z, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer z.Close()
	tr := tar.NewReader(z)
	var links []tar.Header
	remaining := int64(2 << 30)
	for count := 0; ; count++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		remaining -= h.Size
		if remaining < 0 || count > 50000 {
			return errors.New("client archive exceeds extraction limit")
		}
		if !filepath.IsLocal(h.Name) || strings.Contains(h.Name, "\\") || strings.Contains("/"+h.Name+"/", "/../") {
			return fmt.Errorf("unsafe archive path %q", h.Name)
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		// The macOS Vibe bundle uses relative links within Python.framework.
		// Never extract a regular file through a link. Reject absolute targets
		// and every parent traversal, even within a chain of links.
		if h.Typeflag == tar.TypeSymlink && name == "vibe" && strings.HasPrefix(filepath.Clean(h.Name), "_internal/") &&
			filepath.IsLocal(h.Linkname) && !strings.Contains("/"+h.Linkname+"/", "/../") && !strings.Contains(h.Linkname, "\\") {
			links = append(links, *h)
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("unexpected archive entry type for %q", h.Name)
		}
		rel := filepath.Clean(h.Name)
		mode := os.FileMode(0755)
		var dest string
		switch {
		case name == "agy" && rel == "antigravity":
			dest = filepath.Join(stage, "bin", "agy")
		case name == "vibe" && (rel == "vibe-acp" || strings.HasPrefix(rel, "_internal/")):
			dest = filepath.Join(stage, "libexec", "vibe-acp", rel)
			if rel != "vibe-acp" && h.Mode&0111 == 0 {
				mode = 0644
			}
		default:
			continue
		}
		if err = os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, tr)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	if name == "vibe" {
		for _, link := range links {
			dest := filepath.Join(stage, "libexec", "vibe-acp", link.Name)
			if err = os.Symlink(link.Linkname, dest); err != nil {
				return err
			}
		}
		for _, alias := range []string{"vibe", "vibe-acp"} {
			if err = os.Symlink("../libexec/vibe-acp/vibe-acp", filepath.Join(stage, "bin", alias)); err != nil {
				return err
			}
		}
	}
	if !executable(filepath.Join(stage, "bin", name)) {
		return fmt.Errorf("archive lacks executable for %s", name)
	}
	return nil
}

func (m *Manager) npm(ctx context.Context, src source, stage, tmp string) (string, error) {
	spec := piPackage + "@" + src.version
	if m.opts.NPMInstall != nil {
		if err := m.opts.NPMInstall(ctx, stage, spec); err != nil {
			return "", err
		}
	} else {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "npm", "install", "--no-audit", "--no-fund", "--ignore-scripts", "--prefix", stage, spec)
		cmd.Dir = tmp
		cmd.Env = append(RuntimeEnv(m.root), "PATH="+os.Getenv("PATH"), "HOME="+tmp, "NPM_CONFIG_CACHE="+filepath.Join(tmp, "cache"), "NPM_CONFIG_REGISTRY="+m.opts.NPMRegistryURL)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("npm install %s: %w: %.1024s", spec, err, out)
		}
	}
	// npm checks registry integrity for the package and its dependencies.
	const cli = "node_modules/" + piPackage + "/dist/bundle/cli.js"
	data, err := os.ReadFile(filepath.Join(stage, cli))
	if err != nil {
		return "", err
	}
	script := "#!/bin/sh\nexec node \"${0%/*}/../" + cli + "\" \"$@\"\n"
	return fmt.Sprintf("%x", sha256.Sum256(data)), os.WriteFile(filepath.Join(stage, "bin", "pi"), []byte(script), 0755)
}
