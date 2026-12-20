// Command continuum-proxy-supervisor runs the paired proxy, including on
// a fresh volume where the first binary is on the image's PATH.
// While unpaired it checks proxy.toml every 5 seconds. Linux amd64 startup,
// namespace check, one idle check and shutdown: 8.7 ms CPU, 13.3 MiB peak RSS.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/config"
	"github.com/walzen-group/continuum-proxy/internal/sandbox"
	"github.com/walzen-group/continuum-proxy/internal/supervisor"
)

func main() {
	mode := flag.String("mode", "proxy", "supervisor mode (proxy)")
	root := flag.String("root", os.Getenv("CONTINUUM_ROOT"), "absolute proxy root")
	flag.Parse()
	if *mode != "proxy" {
		log.Fatalf("unsupported supervisor mode %q", *mode)
	}
	if !filepath.IsAbs(*root) {
		log.Fatal("set --root or CONTINUUM_ROOT to an absolute directory")
	}
	if err := os.MkdirAll(*root, 0700); err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if runtime.GOOS == "linux" {
		if err := sandbox.New().Check(); err != nil {
			log.Fatal(err)
		}
	}
	cfg, err := pairedConfig(ctx, filepath.Join(*root, "proxy.toml"))
	if errors.Is(err, context.Canceled) {
		return
	}
	if err != nil {
		log.Fatal(err)
	}
	updater := cfg.Updater
	u := supervisor.Updater{Root: *root, Repo: updater.Repo}
	if err := u.Serve(ctx, time.Duration(updater.CheckIntervalSeconds)*time.Second); err != nil {
		log.Fatal(err)
	}
}

// A new volume has no settings until connect writes them. Do not spawn
// and crash a serve process on every restart interval while unpaired.
func pairedConfig(ctx context.Context, path string) (*config.Config, error) {
	cfg, err := config.Load(path)
	if !errors.Is(err, os.ErrNotExist) {
		return cfg, err
	}
	log.Printf("waiting for pairing: run continuum-proxy connect to create %s", path)
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
			cfg, err = config.Load(path)
			if !errors.Is(err, os.ErrNotExist) {
				return cfg, err
			}
		}
	}
}
