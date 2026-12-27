package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/client"
	"github.com/walzen-group/continuum-proxy/internal/harnesses"
	"github.com/walzen-group/continuum-proxy/internal/interactive"
	"github.com/walzen-group/continuum-proxy/internal/pairing"
	"github.com/walzen-group/continuum-proxy/protocol"
)

var version = "dev"

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := Run(ctx, os.Args[1:]); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

func Run(ctx context.Context, args []string) error {
	action := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, args = args[0], args[1:]
	}
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println(version)
		return nil
	}
	root := os.Getenv("CONTINUUM_PROXY_ROOT")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		root = filepath.Join(home, ".continuum-proxy")
	}
	hostname, _ := os.Hostname()
	if name := os.Getenv("CONTINUUM_PROXY_NAME"); name != "" {
		hostname = name
	}
	mode := "browser"
	if action == "serve" {
		mode = "env"
	}
	fs := flag.NewFlagSet(action, flag.ContinueOnError)
	fs.StringVar(&root, "root", root, "proxy state root")
	url := fs.String("url", os.Getenv("CONTINUUM_PROXY_URL"), "Main HTTPS origin")
	fs.StringVar(&mode, "mode", mode, "browser, headless or env")
	fs.StringVar(&hostname, "name", hostname, "machine name")
	terminal := fs.Bool("interactive", false, "run a native terminal session")
	var o interactive.Options
	fs.StringVar(&o.Harness, "harness", "", "agy, claude-code, pi or vibe")
	fs.StringVar(&o.Room, "room", "", "room name")
	fs.StringVar(&o.Project, "project", "", "project name")
	fs.StringVar(&o.Role, "role", "", "session role")
	if err := fs.Parse(args); err != nil {
		return err
	}
	o.Args = fs.Args()
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	cfg, err := client.Read(root)
	if err != nil {
		return err
	}
	switch action {
	case "probe":
		report := cfg.Probe(version)
		if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
			return err
		}
		for name, ok := range report.Checks {
			if !ok {
				return fmt.Errorf("probe failed: %s", name)
			}
		}
		return nil
	case "harness":
		if fs.NArg() != 2 || fs.Arg(0) != "install" {
			return errors.New("usage: harness install <name>")
		}
		m := harnesses.Manager{Root: root, Sources: cfg.Harnesses}
		path, err := m.Ensure(ctx, fs.Arg(1))
		if err != nil {
			return err
		}
		fmt.Println(path)
		return nil
	case "pair", "serve":
	default:
		return fmt.Errorf("unknown command %s", action)
	}
	if *terminal {
		if _, err := o.Register(); err != nil {
			return err
		}
	}
	id, err := pairing.Load(root)
	if action == "pair" || os.IsNotExist(err) && *url != "" {
		pair, stop := context.WithTimeout(ctx, 15*time.Minute)
		defer stop()
		id, err = pairing.Pair(pair, pairing.Options{Root: root, URL: *url, Name: hostname, Mode: protocol.PairMode(mode), Code: os.Getenv("CONTINUUM_PROXY_PAIR_CODE"), Token: os.Getenv("CONTINUUM_PROXY_TOKEN"), Notify: func(r protocol.PairStartResponse) {
			fmt.Fprintf(os.Stderr, "Pair code: %s, expires %s\n", r.Code, r.ExpiresAt)
			if r.BrowserURL != "" {
				fmt.Fprintln(os.Stderr, r.BrowserURL)
				if mode == "browser" {
					go browser(pair, r.BrowserURL)
				}
			}
		}})
	}
	if err != nil {
		return fmt.Errorf("proxy identity: %w", err)
	}
	if action == "pair" {
		fmt.Println("Paired", id.MachineID)
		return nil
	}
	c := client.Client{Config: cfg, Identity: id, Version: version}
	if *terminal {
		c.Terminal = &o
	}
	return c.Run(ctx)
}

func browser(ctx context.Context, url string) {
	name := "xdg-open"
	args := []string{url}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name = "rundll32"
		args = []string{"url.dll,FileProtocolHandler", url}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	exec.CommandContext(ctx, name, args...).Run()
}
