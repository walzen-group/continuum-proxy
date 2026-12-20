package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Only a missing config means the volume is waiting for first pairing.
// An invalid config must stop startup, even if shutdown is also pending.
func TestFirstPairingWaitsOnlyForMissingConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.toml")
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if _, err := pairedConfig(ctx, path); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopping on a fresh volume: %v", err)
	}
	if err := os.WriteFile(path, []byte("harness_mode = 'unknown'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := pairedConfig(ctx, path); err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("invalid settings mistaken for a fresh volume: %v", err)
	}
	if err := os.WriteFile(path, []byte("machine_name = 'Birch'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := pairedConfig(t.Context(), path)
	if err != nil || cfg.MachineName != "Birch" {
		t.Fatalf("existing pairing: %+v, %v", cfg, err)
	}
}
