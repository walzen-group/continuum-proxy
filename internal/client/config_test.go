package client_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/walzen-group/continuum-proxy/internal/client"
	"github.com/walzen-group/continuum-proxy/internal/harnesses"
	"github.com/walzen-group/continuum-proxy/internal/pairing"
)

func TestConfig_AdvertisedModules(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	data := `[accounts.seat]
provider="acme"
account_id="blue"
signed_in=true
[[modules]]
name="render"
service_url="http://localhost:9000"
openapi_path="/spec"
auth_key_file="local.key"
[harnesses.pi]
url="https://example.org/pi"
sha256="test"`
	if err := os.WriteFile(filepath.Join(dir, "proxy.toml"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := client.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Harnesses["pi"].SHA256 != "test" {
		t.Fatal(cfg)
	}
	h := cfg.Hello(t.Context(), pairing.Identity{MachineID: "machine", Name: "desk"}, "v1", &harnesses.Manager{Root: dir, Sources: cfg.Harnesses})
	if len(h.Accounts) != 1 || !h.Accounts[0].SignedIn || len(h.Modules) != 1 || h.Modules[0].OpenAPIPath != "/spec" || h.Modules[0].AuthKeyFile != "" || h.Modules[0].Transport != "proxy" || h.Modules[0].Machines[0] != "machine" {
		t.Fatal(h)
	}
}
