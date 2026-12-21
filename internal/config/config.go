// Package config owns proxy.toml. Only the operator edits grants.
package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

type Config struct {
	Root        string                   `toml:"root"`
	MachineName string                   `toml:"machine_name"`
	DaemonURL   string                   `toml:"daemon_url"`
	MTLS        MTLS                     `toml:"mtls"`
	Harnesses   HarnessesConfig          `toml:"harnesses"`
	HarnessMode string                   `toml:"harness_mode"`
	Sandbox     Sandbox                  `toml:"sandbox"`
	Projects    map[string]ProjectConfig `toml:"projects"`
	Updater     Updater                  `toml:"updater"`
}

type MTLS struct {
	CertFile string `toml:"cert_file"`
	KeyFile  string `toml:"key_file"`
	CAFile   string `toml:"ca_file"`
}

type Sandbox struct {
	ReadPaths  []string `toml:"read_paths"`
	WritePaths []string `toml:"write_paths"`
}

type ProjectConfig struct {
	AllowedRoles []string `toml:"allowed_roles"`
	Capabilities []string `toml:"capabilities"`
	CheckoutPath string   `toml:"checkout_path"`
	ReadPaths    []string `toml:"read_paths"`
	WritePaths   []string `toml:"write_paths"`
}

type HarnessesConfig struct {
	AutoUpdate         *bool             `toml:"auto_update"`
	CheckIntervalHours int               `toml:"check_interval_hours"`
	Versions           map[string]string `toml:"versions"`
}

type Updater struct {
	Repo                 string `toml:"repo"`
	CheckIntervalSeconds int    `toml:"check_interval_seconds"`
}

func (c *Config) defaults(path string) error {
	if c.Root == "" {
		root, err := filepath.Abs(filepath.Dir(path))
		if err != nil {
			return err
		}
		c.Root = root
	}
	if !filepath.IsAbs(c.Root) {
		return fmt.Errorf("proxy root must be absolute: %q", c.Root)
	}
	if c.HarnessMode == "" {
		c.HarnessMode = "direct"
	}
	if c.HarnessMode != "direct" && c.HarnessMode != "paseo" {
		return fmt.Errorf("unknown harness_mode %q: use direct or paseo", c.HarnessMode)
	}
	if c.Harnesses.AutoUpdate == nil {
		enabled := true
		c.Harnesses.AutoUpdate = &enabled
	}
	if c.Harnesses.CheckIntervalHours == 0 {
		c.Harnesses.CheckIntervalHours = 24
	}
	if c.Harnesses.CheckIntervalHours < 0 || c.Harnesses.CheckIntervalHours > 720 {
		return fmt.Errorf("check_interval_hours must be between 0 and 720")
	}
	for name := range c.Harnesses.Versions {
		switch name {
		case "claude", "agy", "pi", "vibe":
		default:
			return fmt.Errorf("unknown harness %q in harnesses.versions", name)
		}
	}
	if c.Updater.CheckIntervalSeconds < 0 || c.Updater.CheckIntervalSeconds > 86400 {
		return fmt.Errorf("check_interval_seconds must be between 0 and 86400")
	}
	return nil
}

func Load(path string) (*Config, error) {
	var c Config
	md, err := toml.DecodeFile(path, &c)
	if err != nil {
		return nil, err
	}
	if unknown := md.Undecoded(); len(unknown) > 0 {
		return nil, fmt.Errorf("%s: unknown setting %s", path, unknown[0])
	}
	if err := c.defaults(path); err != nil {
		return nil, err
	}
	return &c, nil
}

func Save(path string, cfg *Config) error {
	c := *cfg
	if err := c.defaults(path); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".proxy-*.toml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = toml.NewEncoder(f).Encode(c)
	if closeErr := f.Close(); err != nil {
		return err
	} else if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func ProposeReadEdit(path, targetPath string) (string, error) {
	return ProposeEdit(path, "", "read", targetPath)
}

// ProposeEdit returns just the table and replacement assignment. It never
// rewrites the file, nor copies effective grants from a different scope.
func ProposeEdit(path, project, op, target string) (string, error) {
	if !filepath.IsAbs(target) {
		return "", fmt.Errorf("expected an absolute path: %q", target)
	}
	c, err := Load(path)
	if err != nil {
		return "", err
	}
	grants := c.Sandbox
	table := "sandbox"
	if project != "" {
		p, ok := c.Projects[project]
		if !ok {
			return "", fmt.Errorf("unknown project %q", project)
		}
		grants = Sandbox{p.ReadPaths, p.WritePaths}
		table = toml.Key{"projects", project}.String()
	}
	paths := grants.ReadPaths
	switch op {
	case "write":
		paths = grants.WritePaths
	case "read":
	default:
		return "", fmt.Errorf("unknown operation %q", op)
	}
	if slices.Contains(paths, target) {
		return "", nil
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(map[string][]string{op + "_paths": append(paths, target)}); err != nil {
		return "", err
	}
	return "[" + table + "]\n" + strings.TrimSpace(buf.String()), nil
}
