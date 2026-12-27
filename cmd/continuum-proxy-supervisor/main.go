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
	"syscall"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/harnesses"
	"github.com/walzen-group/continuum-proxy/protocol"
)

func main() {
	root := flag.String("root", os.Getenv("CONTINUUM_PROXY_ROOT"), "proxy state root")
	bin := flag.String("binary", "continuum-proxy", "fallback proxy binary")
	poll := flag.Duration("poll", time.Minute, "approved update interval")
	flag.Parse()
	if *root == "" || *poll <= 0 {
		log.Fatal("provide --root and positive --poll")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := Supervise(ctx, *root, *bin, *poll); err != nil {
		log.Fatal(err)
	}
}

func Update(ctx context.Context, root string) (string, error) {
	path := filepath.Join(root, "update.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var u protocol.UpdateAvailable
	if err := json.Unmarshal(data, &u); err != nil {
		return "", err
	}
	dest, err := harnesses.Install(ctx, root, "continuum-proxy", harnesses.Source{URL: u.ReleaseURL, SHA256: u.SHA256}, func(ctx context.Context, candidate string) error {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		data, err := exec.CommandContext(ctx, candidate, "probe", "--root", root).Output()
		if err != nil {
			return err
		}
		var report protocol.ProbeReport
		if err := json.Unmarshal(data, &report); err != nil {
			return err
		}
		if report.Version != u.Version || u.Version == "" || len(report.Checks) == 0 || report.Error != "" {
			return errors.New("unhealthy or wrong version")
		}
		for name, ok := range report.Checks {
			if !ok {
				return fmt.Errorf("failed probe: %s", name)
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return dest, os.Remove(path)
}

func Supervise(ctx context.Context, root, bin string, poll time.Duration) error {
	path := filepath.Join(root, "bin", "continuum-proxy")
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	if _, err := os.Stat(path); err == nil {
		bin = path
	}
	ticks := time.NewTicker(poll)
	defer ticks.Stop()
	for ctx.Err() == nil {
		child, cancel := context.WithCancel(ctx)
		cmd := exec.CommandContext(child, bin, "serve", "--root", root)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if runtime.GOOS != "windows" {
			cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
			cmd.WaitDelay = 5 * time.Second
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Run() }()
	loop:
		for {
			select {
			case <-ctx.Done():
				cancel()
				<-done
				return nil
			case err := <-done:
				cancel()
				log.Printf("proxy exited: %v; restarting", err)
				select {
				case <-time.After(2 * time.Second):
				case <-ctx.Done():
					return nil
				}
				break loop
			case <-ticks.C:
				next, err := Update(ctx, root)
				if err != nil {
					if !os.IsNotExist(err) {
						log.Printf("update retained current binary: %v", err)
					}
					continue
				}
				bin = next
				cancel()
				<-done
				break loop
			}
		}
	}
	return nil
}
