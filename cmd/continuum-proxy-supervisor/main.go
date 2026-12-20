// Command continuum-proxy-supervisor runs the paired proxy, including on
// a fresh volume where the first binary is on the image's PATH.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/config"
	"github.com/walzen-group/continuum-proxy/internal/supervisor"
)

func main() {
	root := flag.String("root", os.Getenv("CONTINUUM_ROOT"), "absolute proxy root")
	flag.Parse()
	if !filepath.IsAbs(*root) {
		log.Fatal("set --root or CONTINUUM_ROOT to an absolute directory")
	}
	if err := os.MkdirAll(*root, 0700); err != nil {
		log.Fatal(err)
	}
	var updater config.Updater
	cfg, err := config.Load(filepath.Join(*root, "proxy.toml"))
	if err == nil {
		updater = cfg.Updater
	} else if !os.IsNotExist(err) {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	u := supervisor.Updater{Root: *root, Repo: updater.Repo}
	if err := u.Serve(ctx, time.Duration(updater.CheckIntervalSeconds)*time.Second); err != nil {
		log.Fatal(err)
	}
}
