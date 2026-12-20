// Package sync manages read-only active/standby room copies (with swarm detach)
// and Direct active/standby Git + Mutagen eligible-files handoff staging.
package sync

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

var (
	ErrRoomDetached      = errors.New("room folder is detached for swarm mode")
	ErrDisallowedRoomDoc = errors.New("room file is not permitted in active/standby copy")

	safeRoomName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	logDateFile  = regexp.MustCompile(`^log/\d{4}-\d{2}-\d{2}\.md$`)
)

// RoomManager keeps read-only (0444) active/standby copies under <root>/tree/rooms/<room>/
// with zero local merging and detaches them completely in swarm mode.
type RoomManager struct {
	mu       sync.Mutex
	root     string
	stateDir string
	detached map[string]bool
}

// NewRoomManager creates a RoomManager rooted at proxyRoot and restores persisted swarm detaches.
func NewRoomManager(proxyRoot string) (*RoomManager, error) {
	if !filepath.IsAbs(proxyRoot) {
		return nil, fmt.Errorf("proxy root must be absolute: %q", proxyRoot)
	}
	m := &RoomManager{
		root:     filepath.Clean(proxyRoot),
		stateDir: filepath.Join(filepath.Clean(proxyRoot), "state", "proxy"),
		detached: map[string]bool{},
	}
	if err := m.loadState(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return m, nil
}

// RoomDir returns <root>/tree/rooms/<room>.
func (m *RoomManager) RoomDir(room string) string {
	return filepath.Join(m.root, "tree", "rooms", room)
}

// IsDetached reports whether room is currently detached for swarm mode.
func (m *RoomManager) IsDetached(room string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.detached[room]
}

// ApplySnapshot refreshes <root>/tree/rooms/<room>/ from Main with 0444 permissions
// and zero local merging. If snap.Mode is "swarm", it detaches and removes the copy.
func (m *RoomManager) ApplySnapshot(snap v1.RoomSnapshot) error {
	if !safeRoomName.MatchString(snap.Room) {
		return fmt.Errorf("invalid room name %q", snap.Room)
	}
	if strings.EqualFold(snap.Mode, "swarm") {
		return m.DetachForSwarm(snap.Room)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.detached[snap.Room] {
		return fmt.Errorf("%w: %s", ErrRoomDetached, snap.Room)
	}
	// Validate every path before mutating disk.
	allowed := make(map[string][]byte, len(snap.Files))
	for rawPath, content := range snap.Files {
		norm := filepath.ToSlash(strings.TrimSpace(rawPath))
		if !isPermittedRoomFile(norm) {
			return fmt.Errorf("%w: %q", ErrDisallowedRoomDoc, rawPath)
		}
		allowed[norm] = content
	}

	dir := m.RoomDir(snap.Room)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Remove stale files not in the new snapshot (no local merging).
	if err := removeStaleRoomFiles(dir, allowed); err != nil {
		return err
	}
	// Replace every permitted file atomically and leave it mode 0444.
	for norm, content := range allowed {
		dest := filepath.Join(dir, filepath.FromSlash(norm))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		// Ensure an existing 0444 target can be replaced by rename (rename only
		// needs dir write permission, and removing stale read-only files is safe).
		if err := writeReadOnlyAtomic(dest, content); err != nil {
			return err
		}
	}
	return nil
}

// DetachForSwarm stops room sync, removes any old room copy under <root>/tree/rooms/<room>/,
// and marks the room detached persistently so snapshots stay blocked throughout swarm mode.
func (m *RoomManager) DetachForSwarm(room string) error {
	if !safeRoomName.MatchString(room) {
		return fmt.Errorf("invalid room name %q", room)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.detached[room] = true
	if err := m.saveState(); err != nil {
		return err
	}
	return removeWritableTree(m.RoomDir(room))
}

// EnableDirectSync clears swarm detach state for a room returning to active/standby mode.
func (m *RoomManager) EnableDirectSync(room string) error {
	if !safeRoomName.MatchString(room) {
		return fmt.Errorf("invalid room name %q", room)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.detached, room)
	return m.saveState()
}

func isPermittedRoomFile(slash string) bool {
	if slash == "" || strings.HasPrefix(slash, "/") || strings.ContainsRune(slash, 0) {
		return false
	}
	if slices.Contains(strings.Split(slash, "/"), "..") {
		return false
	}
	if slash == "notes.md" || slash == "project.md" {
		return true
	}
	return logDateFile.MatchString(slash)
}

func writeReadOnlyAtomic(dest string, content []byte) error {
	dir := filepath.Dir(dest)
	f, err := os.CreateTemp(dir, ".room-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(content); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o444); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		return err
	}
	return os.Chmod(dest, 0o444)
}

func removeStaleRoomFiles(dir string, keep map[string][]byte) error {
	var stale []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		norm := filepath.ToSlash(rel)
		if _, ok := keep[norm]; !ok {
			stale = append(stale, path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, path := range stale {
		_ = os.Chmod(path, 0o600)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func removeWritableTree(dir string) error {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(path, 0o700)
		} else if d.Type()&fs.ModeSymlink == 0 {
			_ = os.Chmod(path, 0o600)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

func (m *RoomManager) statePath() string {
	return filepath.Join(m.stateDir, "room-sync.json")
}

func (m *RoomManager) loadState() error {
	data, err := os.ReadFile(m.statePath())
	if err != nil {
		return err
	}
	var saved struct {
		Detached []string `json:"detached"`
	}
	if err := json.Unmarshal(data, &saved); err != nil {
		return err
	}
	for _, room := range saved.Detached {
		if safeRoomName.MatchString(room) {
			m.detached[room] = true
		}
	}
	return nil
}

func (m *RoomManager) saveState() error {
	if err := os.MkdirAll(m.stateDir, 0o700); err != nil {
		return err
	}
	detached := make([]string, 0, len(m.detached))
	for room, off := range m.detached {
		if off {
			detached = append(detached, room)
		}
	}
	slices.Sort(detached)
	data, err := json.MarshalIndent(struct {
		Detached []string `json:"detached"`
	}{Detached: detached}, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(m.stateDir, ".room-sync-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(append(data, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, m.statePath())
}
