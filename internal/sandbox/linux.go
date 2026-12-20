package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type linux struct{}

func runtimeMounts() []string {
	args := []string{"--die-with-parent", "--new-session", "--unshare-pid", "--unshare-ipc",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp"}
	for _, path := range []string{
		"/nix/store", "/nix/var/nix/profiles/default", "/run/current-system/sw",
		"/usr/bin", "/usr/lib", "/usr/lib64", "/usr/share", "/bin", "/lib", "/lib64",
		"/etc/ld.so.cache", "/etc/resolv.conf", "/etc/hosts", "/etc/nsswitch.conf",
		"/etc/ssl/certs", "/etc/ssl/cert.pem",
	} {
		args = append(args, "--ro-bind-try", path, path)
	}
	return args
}

// ProbeNamespaces exercises the same namespace creation as the real launch.
// The probe starts only true, never a harness.
func ProbeNamespaces() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	args := append(runtimeMounts(), "--chdir", "/", "--", "/bin/sh", "-c", "true")
	probe := exec.CommandContext(ctx, "bwrap", args...)
	probe.Env = []string{}
	output, err := probe.CombinedOutput()
	if err != nil {
		return fmt.Errorf("bubblewrap namespace check failed; refusing to start the agent: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}
func (linux) Check() error { return ProbeNamespaces() }

func (l linux) Command(ctx context.Context, p Policy, program string, args []string) (*exec.Cmd, error) {
	if err := l.Check(); err != nil {
		return nil, err
	}
	flags, err := BubblewrapArgs(p)
	if err != nil {
		return nil, err
	}
	flags = append(flags, "--", program)
	return command(ctx, p, "bwrap", append(flags, args...)...), nil
}

// Start with an empty filesystem, not a read-only copy of the host. Nix
// profile links resolve into the store. Only selected host runtime files
// are visible outside grants; /tmp and /dev belong to the new namespace.
func BubblewrapArgs(p Policy) ([]string, error) {
	r, err := compile(p)
	if err != nil {
		return nil, err
	}
	args := runtimeMounts()
	// Mount ancestors first so a broader read grant cannot hide a narrower
	// writable folder. Writes also imply reads.
	slices.Sort(r.reads)
	for _, path := range r.reads {
		args = append(args, "--ro-bind", path, path)
	}
	// Hide other sessions' credential files, then mount this seat back.
	if info, err := os.Stat(r.seats); err == nil && info.IsDir() {
		args = append(args, "--tmpfs", r.seats)
		if within(r.seat, r.seats) {
			args = append(args, "--bind", r.seat, r.seat)
		}
		args = append(args, "--remount-ro", r.seats)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	slices.Sort(r.writes)
	for _, path := range r.writes {
		if path == r.seat && within(path, r.seats) {
			continue
		}
		args = append(args, "--bind", path, path)
	}
	// Mask denied descendants last. Do not create a mount point under an
	// already hidden parent, or on a path which is not mounted at all.
	var masked []string
	slices.Sort(r.hidden)
	for _, path := range r.hidden {
		covered := func(parent string) bool { return within(path, parent) }
		if slices.ContainsFunc(masked, covered) || within(path, r.seats) && !within(path, r.seat) {
			continue
		}
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			args = append(args, "--perms", "0000", "--tmpfs", path, "--remount-ro", path)
		} else {
			args = append(args, "--ro-bind", "/dev/null", path)
		}
		masked = append(masked, path)
	}
	cwd := r.root
	if p.WorkFolder != "" {
		cwd, err = filepath.EvalSymlinks(p.WorkFolder)
		if err != nil {
			return nil, err
		}
	}
	return append(args, "--chdir", cwd), nil
}
