package sync

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

type fakeMutagen struct {
	syncedDir string
	clean     bool
	detail    string
}

func (f *fakeMutagen) Sync(_ context.Context, stageDir, _ string) error {
	f.syncedDir = stageDir
	return nil
}

func (f *fakeMutagen) Status(_ context.Context, _ string) (bool, string, error) {
	return f.clean, f.detail, nil
}

func gitExec(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(bytes.TrimSpace(out))
}

func initRepoWithIgnored(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitExec(t, dir, "init")
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("dist/\n.cache/\n*.tmp\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "old.txt"), []byte("remove me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitExec(t, dir, "add", ".gitignore", "keep.txt", "old.txt")
	gitExec(t, dir, "commit", "-m", "initial")
	return gitExec(t, dir, "rev-parse", "HEAD")
}

func TestProjectEligibleFilesExcludeGitIgnoredAndBuildOutput(t *testing.T) {
	exerciseCheckout := func(t *testing.T, name, checkout string, expectDotGitFile bool) {
		t.Helper()
		info, err := os.Lstat(filepath.Join(checkout, ".git"))
		if err != nil {
			t.Fatalf("stat .git: %v", err)
		}
		if expectDotGitFile && info.IsDir() {
			t.Fatalf("%s: expected .git worktree file, got dir", name)
		}
		if !expectDotGitFile && !info.IsDir() {
			t.Fatalf("%s: expected .git dir, got file", name)
		}

		// Create ignored build output, cache, working edit, untracked file, and deletion.
		if err := os.MkdirAll(filepath.Join(checkout, "dist"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(checkout, ".cache"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(checkout, "dist", "app.bin"), []byte("ignored build"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(checkout, ".cache", "data"), []byte("ignored cache"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(checkout, "keep.txt"), []byte("v2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(checkout, "new.txt"), []byte("brand new\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(checkout, "old.txt")); err != nil {
			t.Fatal(err)
		}

		root := t.TempDir()
		mut := &fakeMutagen{clean: true}
		syncer := NewProjectSyncer(root, map[string]string{"atlas": checkout}, mut, map[string]string{"atlas": "atlas-sync"})

		snap, err := syncer.CaptureSnapshot(t.Context(), "atlas", 3)
		if err != nil {
			t.Fatalf("CaptureSnapshot: %v", err)
		}
		if snap.GitTip == "" || !snap.IndexClean {
			t.Fatalf("unexpected snap tip/index: %+v", snap)
		}
		if _, ok := snap.EligibleFiles[".git"]; ok {
			t.Fatal(".git must never be eligible")
		}
		if _, ok := snap.EligibleFiles["dist/app.bin"]; ok {
			t.Fatal("ignored build output must never be eligible")
		}
		if _, ok := snap.EligibleFiles[".cache/data"]; ok {
			t.Fatal("ignored cache must never be eligible")
		}
		if _, ok := snap.EligibleFiles["new.txt"]; !ok {
			t.Fatal("untracked eligible file new.txt missing from snapshot")
		}
		if !slices.Contains(snap.DeletedPaths, "old.txt") {
			t.Fatalf("expected old.txt in deleted_paths, got %v", snap.DeletedPaths)
		}
		// Original recovery files must exist outside the checkout.
		for _, f := range []string{"original.json", "index"} {
			if _, err := os.Stat(filepath.Join(syncer.OriginalDir("atlas", 3), f)); err != nil {
				t.Fatalf("missing recoverable %s: %v", f, err)
			}
		}

		// Create a large ignored file during sync (after snapshot, before staging/verify).
		largeIgnored := bytes.Repeat([]byte("X"), 2<<20)
		if err := os.WriteFile(filepath.Join(checkout, "dist", "large.bin"), largeIgnored, 0o644); err != nil {
			t.Fatal(err)
		}

		// Candidate refuses .git and ignored paths.
		badStage := v1.HandoffStageRequest{
			Project:           "atlas",
			AssignmentVersion: 3,
			GitTip:            snap.GitTip,
			EligibleFiles:     map[string]v1.FileDigest{".git": fileDigest([]byte("bad"))},
			FileContents:      map[string][]byte{".git": []byte("bad")},
		}
		if verify, err := syncer.StageCandidate(t.Context(), badStage); err == nil || verify.Matches {
			t.Fatalf("expected .git candidate rejected, got %+v err=%v", verify, err)
		}
		ignoredStage := v1.HandoffStageRequest{
			Project:           "atlas",
			AssignmentVersion: 3,
			GitTip:            snap.GitTip,
			EligibleFiles:     map[string]v1.FileDigest{"dist/large.bin": fileDigest(largeIgnored)},
			FileContents:      map[string][]byte{"dist/large.bin": largeIgnored},
		}
		if verify, err := syncer.StageCandidate(t.Context(), ignoredStage); err == nil || verify.Matches {
			t.Fatalf("expected ignored candidate rejected, got %+v err=%v", verify, err)
		}

		// Stage clean eligible candidate (even though large ignored file exists in checkout).
		req := v1.HandoffStageRequest{
			Project:           "atlas",
			AssignmentVersion: 3,
			GitTip:            snap.GitTip,
			EligibleFiles:     snap.EligibleFiles,
			DeletedPaths:      snap.DeletedPaths,
			FileContents:      snap.FileContents,
		}
		verify, err := syncer.StageCandidate(t.Context(), req)
		if err != nil || !verify.Matches || !verify.MutagenClean {
			t.Fatalf("StageCandidate failed: %+v err=%v", verify, err)
		}
		// Mutagen must point at the separate staging folder, never the checkout root.
		if mut.syncedDir != syncer.StageDir("atlas", 3) || mut.syncedDir == checkout {
			t.Fatalf("mutagen synced wrong dir: %q", mut.syncedDir)
		}
		if _, err := os.Stat(filepath.Join(mut.syncedDir, "dist", "large.bin")); !os.IsNotExist(err) {
			t.Fatal("large ignored file leaked into staging folder")
		}
		if _, err := os.Stat(filepath.Join(mut.syncedDir, ".git")); !os.IsNotExist(err) {
			t.Fatal(".git leaked into staging folder")
		}

		// Repeated CaptureSnapshot after staging returns the full observed staged copy.
		observed, err := syncer.CaptureSnapshot(t.Context(), "atlas", 3)
		if err != nil {
			t.Fatalf("second CaptureSnapshot failed: %v", err)
		}
		if observed.GitTip != req.GitTip || string(observed.FileContents["keep.txt"]) != "v2\n" {
			t.Fatalf("unexpected second snapshot: %+v", observed)
		}

		// Mutagen conflict must fail VerifyCandidate.
		mut.clean = false
		mut.detail = "conflicting edit on keep.txt"
		conflicted, err := syncer.VerifyCandidate(t.Context(), req)
		if err != nil || conflicted.MutagenClean || conflicted.Matches {
			t.Fatalf("expected conflict failure, got %+v err=%v", conflicted, err)
		}

		// Changing the original checkout after snapshot rejects a re-stage attempt.
		mut.clean = true
		if err := os.WriteFile(filepath.Join(checkout, "keep.txt"), []byte("drifted\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if drifted, err := syncer.StageCandidate(t.Context(), req); err == nil || drifted.Matches {
			t.Fatalf("expected changed original rejected, got %+v err=%v", drifted, err)
		}
	}

	t.Run("normal .git directory", func(t *testing.T) {
		repo := filepath.Join(t.TempDir(), "atlas")
		initRepoWithIgnored(t, repo)
		exerciseCheckout(t, "dir", repo, false)
	})

	t.Run("git worktree .git file", func(t *testing.T) {
		mainRepo := filepath.Join(t.TempDir(), "atlas-main")
		initRepoWithIgnored(t, mainRepo)
		wt := filepath.Join(t.TempDir(), "atlas-wt")
		gitExec(t, mainRepo, "worktree", "add", "-b", "wt-branch", wt)
		exerciseCheckout(t, "worktree", wt, true)
	})
}
