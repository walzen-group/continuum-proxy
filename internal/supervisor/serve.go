// Every 5s by default, try to claim update.json, then check applying.json.
// Linux amd64, startup + one idle check + shutdown with a stub child:
// 13.5 ms CPU, 11.6 MiB peak RSS, no network.
// Only the paired serve process queues approved releases. No latest-tag poll.
package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

func publish(path string, value any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := errors.Join(json.NewEncoder(f).Encode(value), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// RequestUpdate publishes the latest approved target from the mTLS channel.
// The sandbox hides this directory from every agent.
func RequestUpdate(root string, cmd v1.UpdateCommand) error {
	return publish(filepath.Join(root, "state", "proxy", "update.json"), cmd)
}

func (u *Updater) check(ctx context.Context) (bool, error) {
	dir := filepath.Join(u.Root, "state", "proxy")
	pending := filepath.Join(dir, "update.json")
	active := filepath.Join(dir, "applying.json")
	if err := os.Rename(pending, active); err != nil && !os.IsNotExist(err) {
		return false, err
	}
	data, err := os.ReadFile(active)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var cmd v1.UpdateCommand
	var result ProbeOutcome
	if err = json.Unmarshal(data, &cmd); err != nil {
		result.Err = err
	} else {
		result, err = u.Apply(ctx, cmd.TargetCommit, cmd.ReleaseURL, cmd.RequiredFunctions)
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if reportErr := publish(filepath.Join(dir, "probe-report.json"), result.Report()); reportErr != nil {
		return false, reportErr
	}
	return err == nil, errors.Join(err, os.Remove(active))
}

// Serve restarts crashes with a delay. A failed update leaves the running
// process alone. A successful one drains it before starting its replacement.
func (u *Updater) Serve(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		child, stop := context.WithCancel(ctx)
		cmd := u.command(child, "serve")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		if err := cmd.Start(); err != nil {
			stop()
			return fmt.Errorf("start proxy: %w", err)
		}
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
	running:
		for {
			select {
			case <-ctx.Done():
				stop()
				<-exited
				return nil
			case err := <-exited:
				stop()
				if ctx.Err() != nil {
					return nil
				}
				log.Printf("proxy exited (%v); restarting in 2 seconds", err)
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(2 * time.Second):
				}
				break running
			case <-ticker.C:
				restart, err := u.check(ctx)
				if err != nil && ctx.Err() == nil {
					log.Printf("proxy update: %v", err)
				}
				if restart {
					stop()
					<-exited
					break running
				}
			}
		}
	}
	return nil
}
