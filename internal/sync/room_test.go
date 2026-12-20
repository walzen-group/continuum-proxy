package sync

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

func TestRoomSyncReadOnlyAndSwarmDetach(t *testing.T) {
	root := t.TempDir()
	mgr, err := NewRoomManager(root)
	if err != nil {
		t.Fatal(err)
	}

	// Disallowed files must be rejected without creating the room copy.
	if err := mgr.ApplySnapshot(v1.RoomSnapshot{
		Room:     "atlas",
		Mode:     "direct",
		ReadOnly: true,
		Files: map[string][]byte{
			"notes.md":   []byte("ok"),
			"secret.env": []byte("nope"),
		},
	}); !errors.Is(err, ErrDisallowedRoomDoc) {
		t.Fatalf("got %v, want ErrDisallowedRoomDoc", err)
	}
	if err := mgr.ApplySnapshot(v1.RoomSnapshot{
		Room:     "atlas",
		Mode:     "direct",
		ReadOnly: true,
		Files: map[string][]byte{
			"log/not-a-date.md": []byte("bad"),
		},
	}); !errors.Is(err, ErrDisallowedRoomDoc) {
		t.Fatalf("got %v, want ErrDisallowedRoomDoc for bad log name", err)
	}

	// Apply permitted snapshot and verify 0444 read-only mode.
	err = mgr.ApplySnapshot(v1.RoomSnapshot{
		Room:     "atlas",
		Mode:     "direct",
		ReadOnly: true,
		Files: map[string][]byte{
			"notes.md":          []byte("v1 notes\n"),
			"project.md":        []byte("v1 project\n"),
			"log/2026-12-20.md": []byte("day 1\n"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	roomDir := mgr.RoomDir("atlas")
	for _, rel := range []string{"notes.md", "project.md", "log/2026-12-20.md"} {
		info, err := os.Stat(filepath.Join(roomDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("stat %s: %v", rel, err)
		}
		if info.Mode().Perm() != 0o444 {
			t.Fatalf("%s mode=%o, want 0444", rel, info.Mode().Perm())
		}
	}

	// Refresh overwrites with Main's copy (zero local merging) and removes stale files.
	err = mgr.ApplySnapshot(v1.RoomSnapshot{
		Room:     "atlas",
		Mode:     "direct",
		ReadOnly: true,
		Files: map[string][]byte{
			"notes.md": []byte("v2 notes\n"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(roomDir, "notes.md"))
	if err != nil || string(got) != "v2 notes\n" {
		t.Fatalf("notes.md=%q err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(roomDir, "project.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale project.md should have been removed")
	}

	// DetachForSwarm removes room folder and persists detach across restarts.
	if err := mgr.DetachForSwarm("atlas"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(roomDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("room folder should be removed after DetachForSwarm")
	}
	reloaded, err := NewRoomManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.IsDetached("atlas") {
		t.Fatal("expected swarm detach state to persist")
	}
	if err := reloaded.ApplySnapshot(v1.RoomSnapshot{
		Room:     "atlas",
		Mode:     "direct",
		ReadOnly: true,
		Files:    map[string][]byte{"notes.md": []byte("should not land")},
	}); !errors.Is(err, ErrRoomDetached) {
		t.Fatalf("got %v, want ErrRoomDetached", err)
	}
	if _, err := os.Stat(roomDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("detached room folder must stay absent during swarm mode")
	}
}
