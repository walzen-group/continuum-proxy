// Package supervisor installs releases approved by Main and supervises serve.
package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

// One supervisor serializes updates for each root.
type Updater struct {
	Root   string
	Repo   string
	Client *http.Client
}

type ProbeOutcome struct {
	Commit             string
	AvailableFunctions []string
	MissingFunctions   []string
	RolledBack         bool
	Err                error
}

func (p ProbeOutcome) Report() v1.ProbeReport {
	r := v1.ProbeReport{Commit: p.Commit, AvailableFunctions: p.AvailableFunctions, MissingFunctions: p.MissingFunctions, RolledBack: p.RolledBack}
	if p.Err != nil {
		r.Error = p.Err.Error()
	}
	return r
}

func (u *Updater) command(ctx context.Context, verb string) *exec.Cmd {
	current := filepath.Join(u.Root, "current")
	bin := filepath.Join(current, "continuum-proxy")
	// A fresh image supplies a bootstrap binary before the first install.
	if _, err := os.Lstat(current); os.IsNotExist(err) {
		bin = "continuum-proxy"
	}
	cmd := exec.CommandContext(ctx, bin, verb)
	cmd.Dir = u.Root
	cmd.Env = append(os.Environ(), "CONTINUUM_ROOT="+u.Root)
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

func (u *Updater) probe(ctx context.Context, required []string) ProbeOutcome {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	data, err := u.command(ctx, "probe").Output()
	var report v1.ProbeReport
	if err == nil {
		err = json.Unmarshal(data, &report)
	}
	if err == nil && report.Error != "" {
		err = errors.New(report.Error)
	}
	result := ProbeOutcome{Commit: report.Commit, AvailableFunctions: report.AvailableFunctions, Err: err}
	for _, fn := range required {
		if !slices.Contains(report.AvailableFunctions, fn) {
			result.MissingFunctions = append(result.MissingFunctions, fn)
		}
	}
	if err == nil && len(result.MissingFunctions) > 0 {
		result.Err = fmt.Errorf("missing functions: %s", strings.Join(result.MissingFunctions, ", "))
	}
	return result
}

// The replacement link and current are on the same filesystem.
func point(current, target string) error {
	if target == "" {
		return os.Remove(current)
	}
	tmp, err := os.MkdirTemp(filepath.Dir(current), ".link-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	link := filepath.Join(tmp, "current")
	if err := os.Symlink(target, link); err != nil {
		return err
	}
	return os.Rename(link, current)
}

var commitID = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// Apply always downloads and checks the selected build, even for a repair
// of the currently installed revision. No old directory is trusted as a cache.
func (u *Updater) Apply(ctx context.Context, targetCommit, releaseBaseURL string, requiredFunctions []string) (ProbeOutcome, error) {
	if !commitID.MatchString(targetCommit) || !filepath.IsAbs(u.Root) {
		err := errors.New("expected absolute root and hex commit ID")
		return ProbeOutcome{Err: err}, err
	}
	current := filepath.Join(u.Root, "current")
	previous, err := os.Readlink(current)
	if err != nil && !os.IsNotExist(err) {
		return ProbeOutcome{Err: err}, err
	}
	versions := filepath.Join(u.Root, "versions")
	dir := filepath.Join(versions, targetCommit)
	stage := dir + ".staging"
	backup := dir + ".previous"
	var saved, installed, switched bool
	rollback := func(cause error) (ProbeOutcome, error) {
		var restore error
		if switched {
			restore = point(current, previous)
		}
		if installed && restore == nil {
			restore = os.RemoveAll(dir)
		}
		if saved && restore == nil {
			restore = os.Rename(backup, dir)
		}
		// Cancellation of an update must not suppress the recovery check.
		result := u.probe(context.WithoutCancel(ctx), requiredFunctions)
		result.RolledBack = restore == nil && previous != ""
		result.Err = errors.Join(cause, restore, result.Err)
		return result, result.Err
	}
	if err := os.MkdirAll(versions, 0700); err != nil {
		return rollback(err)
	}
	if err := os.RemoveAll(stage); err != nil {
		return rollback(err)
	}
	defer os.RemoveAll(stage)
	if err := u.stage(ctx, strings.TrimRight(releaseBaseURL, "/"), stage); err != nil {
		return rollback(err)
	}
	if _, err := os.Lstat(dir); err == nil {
		if err := os.Rename(dir, backup); err != nil {
			return rollback(err)
		}
		saved = true
	} else if !os.IsNotExist(err) {
		return rollback(err)
	}
	if err := os.Rename(stage, dir); err != nil {
		return rollback(err)
	}
	installed = true
	if err := point(current, dir); err != nil {
		return rollback(err)
	}
	switched = true
	result := u.probe(ctx, requiredFunctions)
	if result.Err != nil {
		return rollback(fmt.Errorf("%s probe: %w", targetCommit, result.Err))
	}
	if result.Commit != targetCommit {
		return rollback(fmt.Errorf("requested commit %s, probe reported %s", targetCommit, result.Commit))
	}
	if saved {
		os.RemoveAll(backup)
	}
	return result, nil
}
