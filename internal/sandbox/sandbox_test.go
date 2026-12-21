package sandbox

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/walzen-group/continuum-proxy/internal/config"
)

// Agents can execute the installed client but cannot replace a future launch.
func TestSandboxProtectsHarnessesDir(t *testing.T) {
	p, _ := fixture(t)
	dir := filepath.Join(p.Root, "harnesses")
	target := filepath.Join(dir, "bin", "pi")
	if !InspectDenial(p, nil, "read", target).Allowed {
		t.Fatal("cannot read wrapper")
	}
	for _, path := range []string{dir, target} {
		p.WritePaths = []string{path}
		if _, err := compile(p); err == nil {
			t.Fatalf("granted %s", path)
		}
	}
}

func fixture(t *testing.T) (Policy, string) {
	t.Helper()
	root := t.TempDir()
	seat := filepath.Join(root, "state", "seats", "42")
	if err := os.MkdirAll(seat, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "secrets"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{MachineName: "Birch", Root: root}
	if err := config.Save(filepath.Join(root, "proxy.toml"), &cfg); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "schema")
	if err := os.WriteFile(outside, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	p := PolicyFor(&cfg, "")
	p.SeatFolder = seat
	return p, outside
}

// The namespace check must fail closed even when bwrap is installed but unusable.
func TestLinuxBubblewrapArgsAndNamespaceCheck(t *testing.T) {
	p, outside := fixture(t)
	p.ReadPaths = []string{outside}
	args, err := BubblewrapArgs(p)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(args, " ")
	for _, want := range []string{"--unshare-pid", "--ro-bind " + p.Root + " " + p.Root, "--bind " + p.SeatFolder + " " + p.SeatFolder, "--ro-bind " + outside + " " + outside, "--tmpfs " + p.Root + "/secrets"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
	if strings.Contains(s, "--ro-bind / /") {
		t.Fatal("exposes host files")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bwrap"), []byte("#!/bin/sh\necho disabled >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if err := ProbeNamespaces(); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("probe: %v", err)
	}
	if cmd, err := ForOS("linux").Command(t.Context(), p, "sh", nil); cmd != nil || err == nil {
		t.Fatal("launched after failed probe")
	}
}

// A link inside the root does not grant its target, and runtime paths must
// not authorize reading the rest of /usr, /bin, or a user's home.
func TestSeatbeltProfileRestrictsUserReadsToRootAndSeparatesOSExceptions(t *testing.T) {
	p, outside := fixture(t)
	profile, err := SeatbeltProfile(p)
	if err != nil {
		t.Fatal(err)
	}
	user, osRules, ok := strings.Cut(profile, "; OS runtime")
	if !ok || !strings.Contains(user, "(deny default)") || !strings.Contains(user, `(subpath "`+p.Root+`")`) || strings.Contains(user, "/usr/lib") || strings.Contains(profile, outside) || strings.Contains(profile, "(allow file-read*)") {
		t.Fatal(profile)
	}
	for _, want := range []string{`(subpath "/usr/lib")`, `(subpath "/System/Library")`, `(literal "/bin/sh")`, `(literal "/dev/tty")`, "file-read-metadata"} {
		if !strings.Contains(osRules, want) {
			t.Errorf("missing %s", want)
		}
	}
	if r := InspectDenial(p, nil, "read", filepath.Join(p.Root, "alias")); r.Allowed {
		t.Fatal("symlink escaped")
	}
	p.ReadPaths = []string{outside}
	profile, err = SeatbeltProfile(p)
	if err != nil || !strings.Contains(profile, `(literal "`+outside+`")`) {
		t.Fatalf("%v: %s", err, profile)
	}
}

// Exercise the shell and a second child under the real native policy
// where the runner supports sandboxing, including Nix-linked shells.
func TestChildCannotEscapeThroughLink(t *testing.T) {
	if runtime.GOOS == "linux" {
		if err := ProbeNamespaces(); err != nil {
			if os.Getenv("CONTINUUM_REQUIRE_BWRAP") == "1" {
				t.Fatal(err)
			}
			t.Skip(err)
		}
	} else if runtime.GOOS != "darwin" {
		t.Skip("no native sandbox")
	}
	p, outside := fixture(t)
	for _, approved := range []bool{false, true} {
		if approved {
			p.ReadPaths = []string{outside}
		}
		cmd, err := New().Command(t.Context(), p, "/bin/sh", []string{"-c", `
 echo ok > "$1/result" || exit 3
 /bin/sh -c 'if [ "$1" = true ]; then
   IFS= read -r value <alias || [ -n "$value" ] || exit 4
   [ "$value" = data ] || exit 5
   ! (echo change >alias)
 else
   ! (exec <alias)
 fi' sh "$2"`, "sh", p.SeatFolder, strconv.FormatBool(approved)})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range cmd.ExtraFiles {
			defer f.Close()
		}
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("approved %v: %v %s", approved, err, output)
		}
	}
}

// A previous session must not be able to turn its workspace into a
// writable grant to a different location on the next launch.
func TestLinkedWorkspaceIsNotAWriteGrant(t *testing.T) {
	p, file := fixture(t)
	p.WorkFolder = filepath.Join(p.Root, "work")
	if err := os.Symlink(filepath.Dir(file), p.WorkFolder); err != nil {
		t.Fatal(err)
	}
	if _, err := BubblewrapArgs(p); err == nil {
		t.Fatal("granted outside writes")
	}
	if _, err := SeatbeltProfile(p); err == nil {
		t.Fatal("granted outside writes")
	}
}

// An unknown OS may never silently execute an unsandboxed command.
func TestUnsupportedPlatformRefusesLaunch(t *testing.T) {
	for _, platform := range []string{"windows", "plan9"} {
		l := ForOS(platform)
		if err := l.Check(); err == nil || !strings.Contains(err.Error(), platform) {
			t.Errorf("check: %v", err)
		}
		if cmd, err := l.Command(t.Context(), Policy{}, "agent", nil); cmd != nil || err == nil || !strings.Contains(err.Error(), "unsupported") {
			t.Fatalf("got %v %v", cmd, err)
		}
	}
}

// Saving the proposed assignment must grant just the resolved file on the
// next launch. Local approval can never supersede a daemon denial.
func TestInspectDenialLocalVsDaemonRule(t *testing.T) {
	p, file := fixture(t)
	alias := filepath.Join(p.Root, "alias")
	r := InspectDenial(p, nil, "read", alias)
	if r.Allowed || r.Machine != "Birch" || r.Op != "read" || r.BlockingSource != "proxy.toml" || r.BlockingRule == "" || !strings.Contains(r.ProposedTOMLEdit, file) {
		t.Fatalf("%+v", r)
	}
	path := filepath.Join(p.Root, "proxy.toml")
	if err := os.WriteFile(path, []byte(r.ProposedTOMLEdit), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p = PolicyFor(cfg, "")
	if !InspectDenial(p, nil, "read", alias).Allowed || InspectDenial(p, nil, "write", file).Allowed || InspectDenial(p, nil, "read", file+"2").Allowed {
		t.Fatal("incorrect grant scope")
	}
	rule := filepath.Dir(file)
	if d := InspectDenial(p, []string{rule}, "read", alias); d.Allowed || d.BlockingSource != "daemon" || d.BlockingRule != rule || d.ProposedTOMLEdit != "" {
		t.Fatalf("%+v", d)
	}
	if d := InspectDenial(p, nil, "write", path); d.Allowed || d.ProposedTOMLEdit != "" {
		t.Fatal("agent can grant itself access")
	}
	p.WritePaths = []string{p.Root}
	if _, err := BubblewrapArgs(p); err == nil {
		t.Fatal("writable proxy controls")
	}
}
