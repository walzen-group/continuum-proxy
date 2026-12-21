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

	"golang.org/x/net/html"
)

type source struct{ version, url, assetsURL string }

var safeVersion = regexp.MustCompile(`^[0-9][0-9A-Za-z._+-]{0,79}$`)

const piPackage = "@earendil-works/pi-coding-agent"

func request(ctx context.Context, client *http.Client, url string, expected int) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == expected {
			return resp, nil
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

func (m *Manager) get(ctx context.Context, url string) (io.ReadCloser, error) {
	resp, err := request(ctx, m.opts.HTTPClient, url, http.StatusOK)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (m *Manager) metadata(ctx context.Context, url string, v any) error {
	body, err := m.get(ctx, url)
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
				body, err := m.get(ctx, opts.ClaudeBaseURL+"/latest")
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
				if err := m.metadata(ctx, opts.NPMRegistryURL+"/"+piPackage+"/latest", &pkg); err != nil {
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
	repo, prefix := "google-antigravity/antigravity-cli", ""
	if name == "vibe" {
		repo, prefix = "mistralai/mistral-vibe", "v"
	}
	releases := strings.TrimRight(opts.GitHubBaseURL, "/") + "/" + repo + "/releases/"
	if version == "" {
		var err error
		version, err = m.latestRelease(ctx, releases, prefix)
		if err != nil {
			return source{}, err
		}
	}
	tag := prefix + version
	platform := strings.Replace(opts.OS, "darwin", "mac", 1)
	arch := strings.Replace(opts.Arch, "amd64", "x64", 1)
	asset := "agy_cli_" + platform + "_" + arch + ".tar.gz"
	if name == "vibe" {
		arch = map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[opts.Arch]
		asset = "vibe-acp-" + opts.OS + "-" + arch + "-" + version + ".tar.gz"
	}
	return source{
		version:   version,
		url:       releases + "download/" + tag + "/" + asset,
		assetsURL: releases + "expanded_assets/" + tag,
	}, nil
}

// Read the public redirect without following it or changing the shared client.
func (m *Manager) latestRelease(ctx context.Context, releases, prefix string) (string, error) {
	client := *m.opts.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := request(ctx, &client, releases+"latest", http.StatusFound)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	location, err := resp.Location()
	if err != nil {
		return "", fmt.Errorf("release redirect: %w", err)
	}
	version, ok := strings.CutPrefix(location.String(), releases+"tag/"+prefix)
	if !ok || !safeVersion.MatchString(version) {
		return "", fmt.Errorf("unexpected release redirect for %s", releases)
	}
	return version, nil
}

// GitHub shows the optional digest beside its link in the same list item.
// Require the exact asset row even when it has no digest: a changed page
// layout must not silently turn off verification for every release.
func (m *Manager) releaseDigest(ctx context.Context, src source) (string, error) {
	body, err := m.get(ctx, src.assetsURL)
	if err != nil {
		return "", err
	}
	defer body.Close()
	href := strings.TrimPrefix(src.url, strings.TrimRight(m.opts.GitHubBaseURL, "/"))
	z := html.NewTokenizer(io.LimitReader(body, 4<<20))
	var matched bool
	var digest string
	record := func(value string) {
		if !strings.HasPrefix(value, "sha256:") {
			return
		}
		if digest != "" && !strings.EqualFold(digest, value) {
			digest = "conflicting digests"
			return
		}
		digest = value
	}
	for {
		switch z.Next() {
		case html.ErrorToken:
			if err := z.Err(); err != io.EOF {
				return "", err
			}
			return "", fmt.Errorf("missing release asset %s", href)
		case html.StartTagToken:
			token := z.Token()
			switch token.Data {
			case "li":
				matched, digest = false, ""
			case "a", "clipboard-copy":
				for _, attr := range token.Attr {
					if token.Data == "a" && attr.Key == "href" && (attr.Val == href || attr.Val == src.url) {
						matched = true
					}
					if token.Data == "clipboard-copy" && attr.Key == "value" {
						record(attr.Val)
					}
				}
			}
		case html.TextToken:
			record(strings.TrimSpace(string(z.Text())))
		case html.EndTagToken:
			if z.Token().Data == "li" && matched {
				if digest == "" {
					return "", nil
				}
				digest = strings.TrimPrefix(digest, "sha256:")
				if _, err := hex.DecodeString(digest); err != nil || len(digest) != 64 {
					return "", fmt.Errorf("invalid digest for %s", href)
				}
				return digest, nil
			}
		}
	}
}

func (m *Manager) fetch(ctx context.Context, name string, src source, stage, tmp string) (string, error) {
	if name == "pi" {
		return m.npm(ctx, src, stage, tmp)
	}
	var expected string
	if name == "claude" {
		var manifest struct {
			Platforms map[string]struct{ Binary, Checksum string }
		}
		if err := m.metadata(ctx, src.url+"/manifest.json", &manifest); err != nil {
			return "", err
		}
		platform := m.opts.OS + "-" + strings.Replace(m.opts.Arch, "amd64", "x64", 1)
		entry := manifest.Platforms[platform]
		if entry.Binary != "claude" || len(entry.Checksum) != 64 {
			return "", fmt.Errorf("invalid Claude manifest for %s", platform)
		}
		src.url += "/" + platform + "/" + entry.Binary
		expected = entry.Checksum
	} else {
		digest, err := m.releaseDigest(ctx, src)
		if err != nil {
			return "", err
		}
		expected = digest
	}
	body, err := m.get(ctx, src.url)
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
	if expected != "" && !strings.EqualFold(expected, digest) {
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
