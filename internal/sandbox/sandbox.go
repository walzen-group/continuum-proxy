package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type Plan struct {
	Project, State string
	Runtime        []string
	Env            []string
}

func (p Plan) Wrap(platform string, argv ...string) ([]string, error) {
	if !filepath.IsAbs(p.State) || !filepath.IsAbs(p.Project) || len(argv) == 0 {
		return nil, errors.New("sandbox requires absolute roots and a command")
	}
	switch platform {
	case "linux":
		args := []string{"bwrap", "--unshare-pid", "--die-with-parent", "--proc", "/proc", "--dev", "/dev", "--ro-bind", filepath.Join(p.State, "empty"), "/tmp"}
		for _, dir := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/nix/store", "/etc/ssl", "/etc/hosts", "/etc/resolv.conf", "/etc/passwd", "/etc/group", "/etc/nsswitch.conf", "/etc/ld.so.cache", "/etc/alternatives"} {
			args = append(args, "--ro-bind-try", dir, dir)
		}
		for _, dir := range p.Runtime {
			args = append(args, "--ro-bind", dir, dir)
		}
		for _, dir := range []string{p.Project, p.State} {
			args = append(args, "--bind", dir, dir)
		}
		args = append(args, "--chdir", p.Project, "--setenv", "TMPDIR", filepath.Join(p.State, "tmp"), "--")
		return append(args, argv...), nil
	case "darwin":
		policy := `(version 1)(deny default)(allow process* sysctl-read mach-lookup network* file-read-metadata)(allow file-read* (subpath "/System")(subpath "/usr")(subpath "/bin")(subpath "/Library")(subpath "/opt/homebrew")(subpath "/private/etc")(subpath "/dev"))`
		for _, dir := range p.Runtime {
			policy += fmt.Sprintf("(allow file-read* (subpath %q))", dir)
		}
		for _, dir := range []string{p.State, p.Project} {
			policy += fmt.Sprintf("(allow file-read* file-write* (subpath %q))", dir)
		}
		return append([]string{"sandbox-exec", "-p", policy}, argv...), nil
	default:
		return nil, errors.New("autonomous sessions require Linux or macOS")
	}
}

var processTree = func(*exec.Cmd) {}

func (p Plan) Command(ctx context.Context, argv ...string) (*exec.Cmd, error) {
	args, err := p.Wrap(runtime.GOOS, argv...)
	if err != nil {
		return nil, err
	}
	for _, dir := range []string{p.Project, filepath.Join(p.State, "tmp"), filepath.Join(p.State, "empty")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = p.Project
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, p.Env...)
	cmd.Env = append(cmd.Env, "TMPDIR="+filepath.Join(p.State, "tmp"), "HOME="+p.State)
	cmd.WaitDelay = 2 * time.Second
	processTree(cmd)
	return cmd, nil
}

func Project(root, project string) (string, error) {
	if project == "" || !filepath.IsLocal(project) || strings.ContainsAny(project, "/\\") || project == "." {
		return "", errors.New("invalid project name")
	}
	return filepath.Join(root, "projects", project), nil
}
