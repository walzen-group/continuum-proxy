package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Pairing and later edits must preserve every project's independent grants.
func TestConfigRoundTripAndProjectCapabilities(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "proxy.toml")
	cfg := Config{Root: root, MachineName: "Birch", DaemonURL: "https://main", MTLS: MTLS{"client", "key", "ca"},
		HarnessMode: "paseo", Sandbox: Sandbox{[]string{"/data"}, []string{"/build"}},
		Projects: map[string]ProjectConfig{"atlas.repo": {[]string{"coder"}, []string{"git"}, "/repos/atlas", []string{"/schema"}, []string{"/out"}}},
		Updater:  Updater{"walzen-group/continuum-proxy", 60}}
	if err := Save(path, &cfg); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil || !reflect.DeepEqual(got, &cfg) {
		t.Fatalf("%+v %v", got, err)
	}
	edit, err := ProposeReadEdit(path, "/more")
	if err != nil || !strings.Contains(edit, `read_paths = ["/data", "/more"]`) || strings.Contains(edit, "write_paths") {
		t.Fatalf("edit %q: %v", edit, err)
	}
	if err := os.WriteFile(path, []byte("machine_name = 'Birch'"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err = Load(path)
	if err != nil || got.Root != root || got.HarnessMode != "direct" {
		t.Fatalf("%+v %v", got, err)
	}
	got.HarnessMode = "other"
	if Save(path, got) == nil {
		t.Fatal("saved invalid harness mode")
	}
}
