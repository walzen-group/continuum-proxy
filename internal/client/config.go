package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/walzen-group/continuum-proxy/internal/harnesses"
	"github.com/walzen-group/continuum-proxy/internal/pairing"
	"github.com/walzen-group/continuum-proxy/internal/runner"
	"github.com/walzen-group/continuum-proxy/protocol"
)

type Config struct {
	Root      string                              `json:"-"`
	Paseo     string                              `json:"paseo"`
	Runtime   []string                            `json:"runtime"`
	Harnesses map[string]harnesses.Source         `json:"harnesses"`
	Accounts  map[string]protocol.ProviderAccount `json:"accounts"`
	Modules   []protocol.ModuleManifest           `json:"modules"`
}

func Read(root string) (Config, error) {
	c := Config{Root: root, Paseo: "paseo"}
	var raw map[string]any
	_, err := toml.DecodeFile(filepath.Join(root, "proxy.toml"), &raw)
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return c, err
	}
	if err = json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	for i, m := range c.Modules {
		if m.Name == "" || m.ServiceURL == "" && m.SocketPath == "" {
			return c, errors.New("module needs name and service_url or socket_path")
		}
		c.Modules[i].Transport = protocol.ModuleTransportProxy
	}
	for name := range c.Harnesses {
		if harnesses.Binary(name) == "" {
			return c, fmt.Errorf("unknown harness %s", name)
		}
	}
	return c, nil
}

func (c Config) Probe(version string) protocol.ProbeReport {
	checks := map[string]bool{}
	for name, path := range map[string]string{"paseo": c.Paseo, "sandbox": map[string]string{"linux": "bwrap", "darwin": "sandbox-exec"}[runtime.GOOS]} {
		if path != "" {
			_, err := exec.LookPath(path)
			checks[name] = err == nil
		}
	}
	_, err := pairing.Load(c.Root)
	checks["pairing"] = err == nil
	return protocol.ProbeReport{Version: version, Checks: checks}
}

func (c Config) Hello(ctx context.Context, id pairing.Identity, version string, m *harnesses.Manager) protocol.Hello {
	h := protocol.Hello{MachineID: id.MachineID, Name: id.Name, OS: runtime.GOOS, Arch: runtime.GOARCH, ProxyVersion: version}
	for _, a := range c.Accounts {
		h.Accounts = append(h.Accounts, a)
	}
	for _, mod := range c.Modules {
		mod.AuthKeyFile = ""
		mod.Machines = []string{id.MachineID}
		h.Modules = append(h.Modules, mod)
	}
	for _, name := range harnesses.Names {
		bin, err := m.Autonomous(ctx, name, false)
		if err != nil && name == "vibe" {
			bin, err = m.Find(name)
		}
		if err != nil {
			continue
		}
		v, err := harnesses.Version(ctx, bin)
		if err != nil {
			continue
		}
		probe, cancel := context.WithTimeout(ctx, 5*time.Second)
		models, err := (runner.Paseo{Path: c.Paseo}).Models(probe, name)
		cancel()
		if err != nil || len(models) == 0 {
			models = c.Harnesses[name].Models
		}
		capabilities := protocol.Capabilities{
			SupportsDirectImages: true, SupportsEffort: true, SupportsUsageAPI: true,
			SupportsNativeCompact: name == "pi" || name == "claude-code", SupportsSteer: true,
			SupportedQueuedPolicies: []protocol.QueuedMessagePolicy{
				protocol.QueuedPolicyQueue, protocol.QueuedPolicyInterrupt, protocol.QueuedPolicySteer,
			},
		}
		h.Harnesses = append(h.Harnesses, protocol.HarnessInfo{Name: name, Version: v, Models: models, Capabilities: capabilities})
	}
	return h
}
