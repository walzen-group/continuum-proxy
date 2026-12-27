package sandbox_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/walzen-group/continuum-proxy/internal/sandbox"
)

func TestPlan_RuntimeMounts(t *testing.T) {
	root := t.TempDir()
	project, e := sandbox.Project(root, "work")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = sandbox.Project(root, "../bad"); e == nil {
		t.Fatal("outside project")
	}
	p := sandbox.Plan{Project: project, State: filepath.Join(root, "state"), Runtime: []string{"/runtime"}}
	args, e := p.Wrap("linux", "paseo")
	if e != nil {
		t.Fatal(e)
	}
	line := strings.Join(args, " ")
	for _, v := range []string{"--unshare-pid", "--die-with-parent", "--ro-bind " + filepath.Join(p.State, "empty") + " /tmp", "--bind " + project + " " + project, "--ro-bind /runtime /runtime", "TMPDIR " + filepath.Join(p.State, "tmp")} {
		if !strings.Contains(line, v) {
			t.Error(v)
		}
	}
	args, e = p.Wrap("darwin", "paseo")
	if e != nil || args[0] != "sandbox-exec" || !strings.Contains(args[2], "file-write*") {
		t.Fatal(args, e)
	}
	if _, e = p.Wrap("windows", "paseo"); e == nil {
		t.Fatal("missing sandbox")
	}
}
