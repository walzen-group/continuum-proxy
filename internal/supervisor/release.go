package supervisor

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

func archiveName() string {
	return "continuum-proxy-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
}

var releaseTag = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]*$`)

// Both assets must come from the configured repository. A command from
// Main selects a release; it cannot choose a new source of executables.
func (u *Updater) checkSource(base string) error {
	repo := u.Repo
	if repo == "" {
		repo = "walzen-group/continuum-proxy"
	}
	src, err := url.Parse(base)
	if err != nil {
		return err
	}
	if src.User != nil || src.RawQuery != "" || src.Fragment != "" {
		return errors.New("invalid release URL")
	}
	if u.Client != nil && src.Scheme == "http" && net.ParseIP(src.Hostname()).IsLoopback() {
		return nil
	}
	tag, ok := strings.CutPrefix(src.Path, "/"+repo+"/releases/download/")
	if src.Scheme != "https" || src.Host != "github.com" || !ok || !releaseTag.MatchString(tag) {
		return fmt.Errorf("expected GitHub Releases download URL for %s", repo)
	}
	return nil
}

func (u *Updater) download(ctx context.Context, addr string, dst io.Writer, limit int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		return err
	}
	client := u.Client
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || len(via) > 5 {
				return errors.New("refused release redirect")
			}
			return nil
		}}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", addr, resp.Status)
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if n > limit {
		return fmt.Errorf("release download exceeds %d bytes", limit)
	}
	return nil
}

func (u *Updater) stage(ctx context.Context, base, stage string) error {
	if err := u.checkSource(base); err != nil {
		return err
	}
	var sums strings.Builder
	if err := u.download(ctx, base+"/SHA256SUMS", &sums, 1<<20); err != nil {
		return err
	}
	var want string
	for _, line := range strings.Split(sums.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == archiveName() {
			if want != "" {
				return errors.New("duplicate platform checksum")
			}
			want = strings.ToLower(fields[0])
		}
	}
	if len(want) != sha256.Size*2 {
		return fmt.Errorf("missing checksum for %s", archiveName())
	}
	archive, err := os.CreateTemp(filepath.Dir(stage), ".release-*")
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	hash := sha256.New()
	if err := u.download(ctx, base+"/"+archiveName(), io.MultiWriter(archive, hash), 256<<20); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != want {
		return fmt.Errorf("checksum mismatch for %s", archiveName())
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := os.Mkdir(stage, 0700); err != nil {
		return err
	}
	return unpack(archive, stage)
}

// CI archives ./ plus a flat list of executables. Reject links, duplicate
// files, nesting, traversal, and oversized or incomplete bundles.
func unpack(src io.Reader, stage string) error {
	gz, err := gzip.NewReader(src)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(io.LimitReader(gz, 512<<20))
	found := false
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeDir && h.Name == "./" {
			continue
		}
		name := strings.TrimPrefix(h.Name, "./")
		switch name {
		case "continuum-proxy":
			found = true
		case "continuum", "continuum-sandbox", "continuum-proxy-supervisor":
		default:
			return fmt.Errorf("unexpected archive entry %q", h.Name)
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("not a regular file: %s", name)
		}
		file, err := os.OpenFile(filepath.Join(stage, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(file, tr)
		if err := errors.Join(copyErr, file.Close()); err != nil {
			return err
		}
	}
	if !found {
		return errors.New("archive has no continuum-proxy")
	}
	return nil
}
