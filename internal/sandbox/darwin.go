package sandbox

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type darwin struct{}

const seatbelt = "/usr/bin/sandbox-exec"

func (darwin) Check() error {
	if _, err := exec.LookPath(seatbelt); err != nil {
		return fmt.Errorf("Seatbelt unavailable; refusing to start the agent: %w", err)
	}
	return nil
}

// Pass a private, already unlinked profile. No agent can replace the file
// between policy generation and sandbox-exec opening it.
func (d darwin) Command(ctx context.Context, p Policy, program string, args []string) (*exec.Cmd, error) {
	if err := d.Check(); err != nil {
		return nil, err
	}
	if program == "" || strings.HasPrefix(program, "-") {
		return nil, fmt.Errorf("invalid sandbox program %q", program)
	}
	profile, err := SeatbeltProfile(p)
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp("", "continuum-*.sb")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(f.Name()); err == nil {
		if _, err = f.WriteString(profile); err == nil {
			_, err = f.Seek(0, 0)
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	cmd := command(ctx, p, seatbelt, append([]string{"-f", "/dev/fd/3", program}, args...)...)
	cmd.ExtraFiles = []*os.File{f}
	return cmd, nil
}

const runtimeRules = `; OS runtime: libraries, shell, terminal and traversal metadata only
(allow file-read* file-map-executable
 (subpath "/usr/lib") (subpath "/System/Library") (literal "/bin/sh"))
(allow file-read* file-write* file-ioctl (literal "/dev/tty") (literal "/dev/null"))
(allow file-read-metadata (literal "/bin") (literal "/dev") (literal "/usr") (literal "/System"))
`

// Seatbelt applies to the entire process tree. File grants use literal,
// never a prefix; a subpath applies only to a resolved directory.
func SeatbeltProfile(p Policy) (string, error) {
	r, err := compile(p)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(`(version 1)
(deny default)
(allow process-exec process-fork)
(allow signal (target self))
(allow network-outbound)
(allow sysctl-read)
; User grants
`)
	parents := map[string]bool{}
	for _, path := range slices.Concat(r.reads, r.writes) {
		info, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		kind := "literal"
		if info.IsDir() {
			kind = "subpath"
		}
		ops := "file-read* file-map-executable"
		if slices.Contains(r.writes, path) {
			ops += " file-write*"
		}
		fmt.Fprintf(&b, "(allow %s (%s %s))\n", ops, kind, strconv.Quote(path))
		for dir := filepath.Dir(path); !parents[dir]; dir = filepath.Dir(dir) {
			parents[dir] = true
		}
	}
	b.WriteString(runtimeRules)
	var dirs []string
	for dir := range parents {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	for _, dir := range dirs {
		fmt.Fprintf(&b, "(allow file-read-metadata (literal %q))\n", dir)
	}
	b.WriteString("; Private paths override all grants\n")
	seats := fmt.Sprintf("(subpath %q)", r.seats)
	if within(r.seat, r.seats) {
		seats = fmt.Sprintf("(require-all %s (require-not (subpath %q)))", seats, r.seat)
	}
	fmt.Fprintf(&b, "(deny file-read* file-write* file-map-executable %s)\n", seats)
	for _, path := range r.hidden {
		fmt.Fprintf(&b, "(deny file-read* file-write* file-map-executable (subpath %q))\n", path)
	}
	return b.String(), nil
}
