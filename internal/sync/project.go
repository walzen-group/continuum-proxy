package sync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

// Mutagen abstracts the Mutagen sync CLI for eligible-files staging directories.
type Mutagen interface {
	Sync(ctx context.Context, stageDir, session string) error
	Status(ctx context.Context, session string) (clean bool, detail string, err error)
}

// ProjectSyncer manages Direct active/standby Git + Mutagen eligible-files snapshots,
// staging (in a separate eligible-files directory), and read-back verification.
type ProjectSyncer struct {
	mu        sync.Mutex
	root      string
	checkouts map[string]string
	mutagen   Mutagen
	sessions  map[string]string // project -> optional Mutagen session name
}

var safeProjectToken = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// NewProjectSyncer creates a ProjectSyncer storing staging and recovery snapshots
// under <proxyRoot>/state/handoffs/.
func NewProjectSyncer(proxyRoot string, checkouts map[string]string, mutagen Mutagen, mutagenSessions map[string]string) *ProjectSyncer {
	cpCheckouts := make(map[string]string, len(checkouts))
	for k, v := range checkouts {
		cpCheckouts[k] = v
	}
	cpSessions := make(map[string]string, len(mutagenSessions))
	for k, v := range mutagenSessions {
		cpSessions[k] = v
	}
	return &ProjectSyncer{
		root:      filepath.Clean(proxyRoot),
		checkouts: cpCheckouts,
		mutagen:   mutagen,
		sessions:  cpSessions,
	}
}

// SetCheckout registers or updates the local checkout path for a project.
func (p *ProjectSyncer) SetCheckout(project, checkoutPath string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checkouts[project] = checkoutPath
}

// StageDir returns the separate eligible-files staging folder for (project, version).
func (p *ProjectSyncer) StageDir(project string, version int64) string {
	return filepath.Join(p.attemptDir(project, version), "stage")
}

// OriginalDir returns the recoverable original snapshot folder for (project, version).
func (p *ProjectSyncer) OriginalDir(project string, version int64) string {
	return filepath.Join(p.attemptDir(project, version), "original")
}

func (p *ProjectSyncer) attemptDir(project string, version int64) string {
	token := safeProjectToken.ReplaceAllString(project, "_")
	return filepath.Join(p.root, "state", "handoffs", fmt.Sprintf("%s-v%d", token, version))
}

func (p *ProjectSyncer) checkoutFor(project string) (string, error) {
	p.mu.Lock()
	dir, ok := p.checkouts[project]
	p.mu.Unlock()
	if !ok || dir == "" {
		return "", fmt.Errorf("no configured checkout for project %q", project)
	}
	return filepath.Abs(dir)
}

func (p *ProjectSyncer) mutagenFor(project string) (Mutagen, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mutagen, p.sessions[project]
}

// CaptureSnapshot captures the recoverable original Git tip, index state, eligible
// working files, new paths, deletions, and file contents.
// On the second request for the same (project, version) after staging has completed,
// it reports the full observed staged copy (including file contents) while keeping
// the original recoverable until verify/switch finishes.
func (p *ProjectSyncer) CaptureSnapshot(ctx context.Context, project string, assignmentVersion int64) (v1.HandoffSnapshotResponse, error) {
	checkout, err := p.checkoutFor(project)
	if err != nil {
		return v1.HandoffSnapshotResponse{Project: project, AssignmentVersion: assignmentVersion, Error: err.Error()}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	stageDir := p.StageDir(project, assignmentVersion)
	tipPath := filepath.Join(p.attemptDir(project, assignmentVersion), "stage.tip")
	if _, err := os.Stat(tipPath); err == nil {
		if _, dirErr := os.Stat(stageDir); dirErr == nil {
			return readObservedStaged(ctx, checkout, stageDir, tipPath, project, assignmentVersion)
		}
	}

	snap, err := captureCheckout(ctx, checkout, project, assignmentVersion)
	if err != nil {
		snap.Error = err.Error()
		return snap, err
	}
	if err := saveOriginal(ctx, checkout, p.OriginalDir(project, assignmentVersion), project, assignmentVersion, snap); err != nil {
		snap.Error = err.Error()
		return snap, err
	}
	return snap, nil
}

// StageCandidate rejects a changed original, fetches req.GitTip if needed, stages
// only Git-eligible files into a separate staging folder (never .git or ignored files),
// optionally triggers Mutagen, and returns full verification via VerifyCandidate.
func (p *ProjectSyncer) StageCandidate(ctx context.Context, req v1.HandoffStageRequest) (v1.HandoffVerifyResponse, error) {
	checkout, err := p.checkoutFor(req.Project)
	if err != nil {
		return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: err.Error()}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	// Ensure original snapshot exists and has not drifted since CaptureSnapshot.
	origPath := filepath.Join(p.OriginalDir(req.Project, req.AssignmentVersion), "original.json")
	origData, err := os.ReadFile(origPath)
	if err != nil {
		return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: "missing original snapshot"}, fmt.Errorf("missing original snapshot: %w", err)
	}
	var orig v1.HandoffSnapshotResponse
	if err := json.Unmarshal(origData, &orig); err != nil {
		return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: err.Error()}, err
	}
	current, err := captureCheckout(ctx, checkout, req.Project, req.AssignmentVersion)
	if err != nil {
		return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: err.Error()}, err
	}
	if !snapshotsEqual(orig, current) {
		detail := "original checkout changed after snapshot"
		return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: detail}, errors.New(detail)
	}

	if err := validateCandidatePathsAndDigests(ctx, checkout, req); err != nil {
		return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: err.Error()}, err
	}
	if err := ensureGitCommit(ctx, checkout, req.GitTip); err != nil {
		return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: err.Error()}, err
	}

	attemptDir := p.attemptDir(req.Project, req.AssignmentVersion)
	stageDir := p.StageDir(req.Project, req.AssignmentVersion)
	if err := os.RemoveAll(stageDir); err != nil {
		return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: err.Error()}, err
	}
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: err.Error()}, err
	}

	root, err := os.OpenRoot(stageDir)
	if err != nil {
		return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: err.Error()}, err
	}
	for _, rel := range slices.Sorted(maps.Keys(req.FileContents)) {
		clean := filepath.FromSlash(rel)
		if err := rootMkdirAll(root, filepath.Dir(clean), 0o700); err != nil {
			root.Close()
			return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: err.Error()}, err
		}
		if err := rootWriteFile(root, clean, req.FileContents[rel], 0o600); err != nil {
			root.Close()
			return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: err.Error()}, err
		}
	}
	root.Close()

	// Save deleted paths metadata so repeated CaptureSnapshot reports deletions accurately.
	metaBytes, err := json.Marshal(struct {
		DeletedPaths []string `json:"deleted_paths"`
	}{DeletedPaths: slices.Sorted(slices.Values(req.DeletedPaths))})
	if err != nil {
		return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: err.Error()}, err
	}
	if err := os.WriteFile(filepath.Join(attemptDir, "stage.meta.json"), metaBytes, 0o600); err != nil {
		return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: err.Error()}, err
	}
	if err := os.WriteFile(filepath.Join(attemptDir, "stage.tip"), []byte(req.GitTip), 0o600); err != nil {
		return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: err.Error()}, err
	}

	mutagen, session := p.mutagenFor(req.Project)
	if mutagen != nil && session != "" {
		if err := mutagen.Sync(ctx, stageDir, session); err != nil {
			return v1.HandoffVerifyResponse{
				Project:           req.Project,
				AssignmentVersion: req.AssignmentVersion,
				MutagenClean:      false,
				Matches:           false,
				MismatchDetail:    fmt.Sprintf("mutagen sync failed: %v", err),
			}, err
		}
	}

	return p.verifyLocked(ctx, checkout, req)
}

// VerifyCandidate reads back the staged Git tip, full eligible path list, SHA-256
// hashes, deletions, and Mutagen conflict state.
func (p *ProjectSyncer) VerifyCandidate(ctx context.Context, req v1.HandoffStageRequest) (v1.HandoffVerifyResponse, error) {
	checkout, err := p.checkoutFor(req.Project)
	if err != nil {
		return v1.HandoffVerifyResponse{Project: req.Project, AssignmentVersion: req.AssignmentVersion, MismatchDetail: err.Error()}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.verifyLocked(ctx, checkout, req)
}

func (p *ProjectSyncer) verifyLocked(ctx context.Context, checkout string, req v1.HandoffStageRequest) (v1.HandoffVerifyResponse, error) {
	res := v1.HandoffVerifyResponse{
		Project:           req.Project,
		AssignmentVersion: req.AssignmentVersion,
		EligibleFiles:     map[string]v1.FileDigest{},
		DeletedPaths:      []string{},
	}
	attemptDir := p.attemptDir(req.Project, req.AssignmentVersion)
	stageDir := p.StageDir(req.Project, req.AssignmentVersion)
	tipRaw, err := os.ReadFile(filepath.Join(attemptDir, "stage.tip"))
	if err != nil {
		res.MismatchDetail = fmt.Sprintf("read staged tip: %v", err)
		return res, nil
	}
	res.GitTip = strings.TrimSpace(string(tipRaw))
	if res.GitTip != "" {
		if _, err := runGit(ctx, checkout, "cat-file", "-e", res.GitTip+"^{commit}"); err != nil {
			res.MismatchDetail = fmt.Sprintf("staged commit %s unavailable: %v", res.GitTip, err)
			return res, nil
		}
	}
	var allPaths []string
	walkErr := filepath.WalkDir(stageDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == stageDir {
			return nil
		}
		rel, err := filepath.Rel(stageDir, path)
		if err != nil {
			return err
		}
		slash := filepath.ToSlash(rel)
		if isGitMetadataPath(slash) {
			return fmt.Errorf("ineligible git metadata found in staging folder: %s", slash)
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("symlink refused in staging folder: %s", slash)
		}
		if d.IsDir() {
			return nil
		}
		allPaths = append(allPaths, slash)
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		res.EligibleFiles[slash] = fileDigest(data)
		return nil
	})
	if walkErr != nil {
		res.MismatchDetail = walkErr.Error()
		return res, nil
	}
	if len(allPaths) > 0 {
		ignored, err := gitCheckIgnore(ctx, checkout, allPaths)
		if err != nil {
			res.MismatchDetail = err.Error()
			return res, nil
		}
		if len(ignored) > 0 {
			res.MismatchDetail = fmt.Sprintf("ignored paths found in staging folder: %s", strings.Join(ignored, ", "))
			return res, nil
		}
	}
	for _, del := range slices.Sorted(slices.Values(req.DeletedPaths)) {
		if !isEligiblePath(del) {
			res.MismatchDetail = fmt.Sprintf("ineligible deleted path %q", del)
			return res, nil
		}
		if _, err := os.Lstat(filepath.Join(stageDir, filepath.FromSlash(del))); !errors.Is(err, os.ErrNotExist) {
			res.MismatchDetail = fmt.Sprintf("deleted path still present in staging folder: %s", del)
			return res, nil
		}
		res.DeletedPaths = append(res.DeletedPaths, del)
	}

	mutagen, session := p.mutagenFor(req.Project)
	if mutagen != nil && session != "" {
		clean, detail, err := mutagen.Status(ctx, session)
		if err != nil {
			res.MutagenClean = false
			res.MismatchDetail = fmt.Sprintf("mutagen status failed: %v", err)
			return res, nil
		}
		res.MutagenClean = clean
		if !clean {
			res.MismatchDetail = "mutagen conflict: " + detail
			return res, nil
		}
	} else {
		res.MutagenClean = true
	}

	if res.GitTip != req.GitTip {
		res.MismatchDetail = fmt.Sprintf("git tip mismatch: want %s, got %s", req.GitTip, res.GitTip)
		return res, nil
	}
	if !maps.Equal(req.EligibleFiles, res.EligibleFiles) {
		res.MismatchDetail = "eligible file list or SHA-256 digests differ"
		return res, nil
	}
	wantDel := slices.Sorted(slices.Values(req.DeletedPaths))
	if !slices.Equal(wantDel, res.DeletedPaths) {
		res.MismatchDetail = "deleted paths differ"
		return res, nil
	}
	res.Matches = true
	return res, nil
}

// ListEligibleFiles returns all Git-eligible paths currently in checkout, excluding
// .git (file or directory), symlinks, and Git-ignored files/caches/build outputs.
func ListEligibleFiles(ctx context.Context, checkout string) ([]string, error) {
	tip, err := runGit(ctx, checkout, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	paths, _, err := collectEligiblePaths(ctx, checkout, tip)
	return paths, err
}

func captureCheckout(ctx context.Context, checkout, project string, version int64) (v1.HandoffSnapshotResponse, error) {
	snap := v1.HandoffSnapshotResponse{
		Project:           project,
		AssignmentVersion: version,
		EligibleFiles:     map[string]v1.FileDigest{},
		DeletedPaths:      []string{},
		FileContents:      map[string][]byte{},
	}
	tip, err := runGit(ctx, checkout, "rev-parse", "HEAD")
	if err != nil {
		return snap, err
	}
	snap.GitTip = tip
	snap.GitBase = tip
	if mergeBase, err := runGit(ctx, checkout, "merge-base", "HEAD", "origin/main"); err == nil && mergeBase != "" {
		snap.GitBase = mergeBase
	}
	idxTree, err := runGit(ctx, checkout, "write-tree")
	if err != nil {
		return snap, err
	}
	headTree, err := runGit(ctx, checkout, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return snap, err
	}
	snap.IndexClean = idxTree == headTree

	candidates, deleted, err := collectEligiblePaths(ctx, checkout, tip)
	if err != nil {
		return snap, err
	}
	// Re-verify every candidate path with git check-ignore so files created or
	// ignored during sync never enter the snapshot.
	ignoredSet := map[string]bool{}
	if len(candidates) > 0 {
		ignored, err := gitCheckIgnore(ctx, checkout, candidates)
		if err != nil {
			return snap, err
		}
		for _, path := range ignored {
			ignoredSet[path] = true
		}
	}

	root, err := os.OpenRoot(checkout)
	if err != nil {
		return snap, err
	}
	defer root.Close()

	delSet := map[string]bool{}
	for _, d := range deleted {
		if isEligiblePath(d) && !ignoredSet[d] {
			delSet[d] = true
		}
	}
	for _, slash := range candidates {
		if ignoredSet[slash] || !isEligiblePath(slash) {
			continue
		}
		info, err := checkRegularEligible(root, slash)
		if errors.Is(err, fs.ErrNotExist) {
			delSet[slash] = true
			continue
		}
		if err != nil {
			return snap, err
		}
		data, err := rootReadFile(root, filepath.FromSlash(slash))
		if err != nil {
			return snap, err
		}
		if int64(len(data)) != info.Size() {
			return snap, fmt.Errorf("file changed during capture: %s", slash)
		}
		snap.EligibleFiles[slash] = fileDigest(data)
		snap.FileContents[slash] = data
	}
	for del := range delSet {
		if _, present := snap.EligibleFiles[del]; !present {
			snap.DeletedPaths = append(snap.DeletedPaths, del)
		}
	}
	slices.Sort(snap.DeletedPaths)
	return snap, nil
}

func collectEligiblePaths(ctx context.Context, checkout, tip string) (present []string, deleted []string, err error) {
	seen := map[string]bool{}
	tracked := map[string]bool{}

	treeRaw, err := runGitRaw(ctx, checkout, "ls-tree", "-rz", tip)
	if err != nil {
		return nil, nil, err
	}
	for _, rec := range strings.Split(treeRaw, "\x00") {
		if rec == "" {
			continue
		}
		meta, path, ok := strings.Cut(rec, "\t")
		if !ok || !isEligiblePath(path) {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) == 3 && (fields[0] == "100644" || fields[0] == "100755") {
			tracked[path] = true
			seen[path] = true
		}
	}

	lsRaw, err := runGitRaw(ctx, checkout, "ls-files", "--cached", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, nil, err
	}
	for _, path := range strings.Split(lsRaw, "\x00") {
		if path != "" && isEligiblePath(path) {
			seen[path] = true
		}
	}

	// Consult git status explicitly to capture any deletions or untracked changes.
	statusRaw, err := runGitRaw(ctx, checkout, "status", "--porcelain=v1", "-z")
	if err != nil {
		return nil, nil, err
	}
	entries := strings.Split(statusRaw, "\x00")
	for i := 0; i < len(entries); i++ {
		entry := entries[i]
		if len(entry) < 4 {
			continue
		}
		code := entry[:2]
		path := entry[3:]
		if strings.ContainsAny(code, "RC") && i+1 < len(entries) {
			// In porcelain -z, R/C puts the new path first and the original path next.
			origPath := entries[i+1]
			i++
			if isEligiblePath(origPath) && tracked[origPath] {
				deleted = append(deleted, origPath)
			}
		}
		if !isEligiblePath(path) {
			continue
		}
		if strings.ContainsRune(code, 'D') {
			deleted = append(deleted, path)
			delete(seen, path)
			continue
		}
		seen[path] = true
	}

	// Filter out ignored files from untracked/status entries while keeping tracked files.
	var untrackedCheck []string
	for path := range seen {
		if !tracked[path] {
			untrackedCheck = append(untrackedCheck, path)
		}
	}
	ignoredSet := map[string]bool{}
	if len(untrackedCheck) > 0 {
		ignored, err := gitCheckIgnore(ctx, checkout, untrackedCheck)
		if err != nil {
			return nil, nil, err
		}
		for _, p := range ignored {
			ignoredSet[p] = true
		}
	}
	for path := range seen {
		if !ignoredSet[path] {
			present = append(present, path)
		}
	}
	slices.Sort(present)
	slices.Sort(deleted)
	deleted = slices.Compact(deleted)
	return present, deleted, nil
}

func readObservedStaged(ctx context.Context, checkout, stageDir, tipPath, project string, version int64) (v1.HandoffSnapshotResponse, error) {
	res := v1.HandoffSnapshotResponse{
		Project:           project,
		AssignmentVersion: version,
		EligibleFiles:     map[string]v1.FileDigest{},
		DeletedPaths:      []string{},
		FileContents:      map[string][]byte{},
		IndexClean:        true,
	}
	tipRaw, err := os.ReadFile(tipPath)
	if err != nil {
		return res, err
	}
	res.GitTip = strings.TrimSpace(string(tipRaw))
	res.GitBase = res.GitTip
	if metaRaw, err := os.ReadFile(filepath.Join(filepath.Dir(tipPath), "stage.meta.json")); err == nil {
		var meta struct {
			DeletedPaths []string `json:"deleted_paths"`
		}
		if json.Unmarshal(metaRaw, &meta) == nil && meta.DeletedPaths != nil {
			res.DeletedPaths = slices.Sorted(slices.Values(meta.DeletedPaths))
		}
	}
	var paths []string
	err = filepath.WalkDir(stageDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == stageDir {
			return err
		}
		rel, err := filepath.Rel(stageDir, path)
		if err != nil {
			return err
		}
		slash := filepath.ToSlash(rel)
		if isGitMetadataPath(slash) {
			return fmt.Errorf("ineligible git metadata in staging dir: %s", slash)
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("symlink refused in staging dir: %s", slash)
		}
		if d.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		paths = append(paths, slash)
		res.EligibleFiles[slash] = fileDigest(data)
		res.FileContents[slash] = data
		return nil
	})
	if err != nil {
		return res, err
	}
	if len(paths) > 0 {
		ignored, err := gitCheckIgnore(ctx, checkout, paths)
		if err != nil {
			return res, err
		}
		if len(ignored) > 0 {
			return res, fmt.Errorf("ignored paths in staging dir: %s", strings.Join(ignored, ", "))
		}
	}
	return res, nil
}

func saveOriginal(ctx context.Context, checkout, dir, project string, version int64, snap v1.HandoffSnapshotResponse) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	token := safeProjectToken.ReplaceAllString(project, "_")
	ref := fmt.Sprintf("refs/continuum/handoffs/%s-v%d", token, version)
	if _, err := runGit(ctx, checkout, "update-ref", ref, snap.GitTip); err != nil {
		return err
	}
	indexPath, err := runGit(ctx, checkout, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return err
	}
	idxData, err := os.ReadFile(indexPath)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "index"), idxData, 0o600); err != nil {
		return err
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "original.json"), data, 0o600)
}

func validateCandidatePathsAndDigests(ctx context.Context, checkout string, req v1.HandoffStageRequest) error {
	var paths []string
	for rel, digest := range req.EligibleFiles {
		if !isEligiblePath(rel) {
			return fmt.Errorf("ineligible path in candidate: %q", rel)
		}
		data, ok := req.FileContents[rel]
		if !ok {
			return fmt.Errorf("missing file content for %q", rel)
		}
		got := fileDigest(data)
		if got != digest {
			return fmt.Errorf("digest mismatch for %q", rel)
		}
		paths = append(paths, rel)
	}
	for rel := range req.FileContents {
		if !isEligiblePath(rel) {
			return fmt.Errorf("ineligible path in candidate contents: %q", rel)
		}
		if _, ok := req.EligibleFiles[rel]; !ok {
			return fmt.Errorf("file content %q missing from eligible_files", rel)
		}
	}
	for _, rel := range req.DeletedPaths {
		if !isEligiblePath(rel) {
			return fmt.Errorf("ineligible deleted path in candidate: %q", rel)
		}
	}
	if len(paths) > 0 {
		ignored, err := gitCheckIgnore(ctx, checkout, paths)
		if err != nil {
			return err
		}
		if len(ignored) > 0 {
			return fmt.Errorf("refusing ignored candidate paths: %s", strings.Join(ignored, ", "))
		}
	}
	return nil
}

func ensureGitCommit(ctx context.Context, checkout, tip string) error {
	if tip == "" {
		return errors.New("missing git_tip")
	}
	if _, err := runGit(ctx, checkout, "cat-file", "-e", tip+"^{commit}"); err == nil {
		return nil
	}
	if _, err := runGit(ctx, checkout, "fetch", "--no-tags", "origin", tip); err != nil {
		return fmt.Errorf("fetch commit %s from origin: %w", tip, err)
	}
	_, err := runGit(ctx, checkout, "cat-file", "-e", tip+"^{commit}")
	return err
}

func snapshotsEqual(a, b v1.HandoffSnapshotResponse) bool {
	if a.GitTip != b.GitTip || !maps.Equal(a.EligibleFiles, b.EligibleFiles) {
		return false
	}
	return slices.Equal(slices.Sorted(slices.Values(a.DeletedPaths)), slices.Sorted(slices.Values(b.DeletedPaths)))
}

func isGitMetadataPath(slash string) bool {
	for _, seg := range strings.Split(slash, "/") {
		if seg == ".git" {
			return true
		}
	}
	return false
}

func isEligiblePath(raw string) bool {
	if raw == "" || strings.HasPrefix(raw, "/") || strings.ContainsRune(raw, 0) {
		return false
	}
	slash := filepath.ToSlash(raw)
	if strings.HasPrefix(slash, "/") || isGitMetadataPath(slash) {
		return false
	}
	if slices.Contains(strings.Split(slash, "/"), "..") {
		return false
	}
	return filepath.IsLocal(filepath.FromSlash(slash))
}

func checkRegularEligible(root *os.Root, slash string) (fs.FileInfo, error) {
	if !isEligiblePath(slash) {
		return nil, fmt.Errorf("ineligible path: %q", slash)
	}
	clean := filepath.FromSlash(slash)
	for dir := filepath.Dir(clean); dir != "."; dir = filepath.Dir(dir) {
		info, err := root.Lstat(dir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("non-directory component: %s", dir)
		}
	}
	info, err := root.Lstat(clean)
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("symlink excluded: %s", slash)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", slash)
	}
	return info, nil
}

func gitCheckIgnore(ctx context.Context, checkout string, paths []string) ([]string, error) {
	var in bytes.Buffer
	for _, path := range paths {
		in.WriteString(path)
		in.WriteByte(0)
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, "git", "-C", checkout, "check-ignore", "--stdin", "-z")
	cmd.Stdin = &in
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return nil, nil
		}
		return nil, fmt.Errorf("git check-ignore: %w", err)
	}
	var ignored []string
	for _, item := range strings.Split(string(out), "\x00") {
		if item != "" {
			ignored = append(ignored, filepath.ToSlash(item))
		}
	}
	slices.Sort(ignored)
	return ignored, nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := runGitRaw(ctx, dir, args...)
	return strings.TrimRight(out, "\r\n"), err
}

func runGitRaw(ctx context.Context, dir string, args ...string) (string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", fmt.Errorf("git %s: %s: %w", strings.Join(args, " "), strings.TrimSpace(string(exitErr.Stderr)), err)
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return string(out), nil
}

func fileDigest(data []byte) v1.FileDigest {
	sum := sha256.Sum256(data)
	return v1.FileDigest{
		SHA256: hex.EncodeToString(sum[:]),
		Size:   int64(len(data)),
	}
}

func rootMkdirAll(root *os.Root, rel string, perm fs.FileMode) error {
	rel = filepath.Clean(rel)
	if rel == "." || rel == "" {
		return nil
	}
	cur := ""
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "" || part == "." {
			continue
		}
		if cur == "" {
			cur = part
		} else {
			cur = filepath.Join(cur, part)
		}
		if err := root.Mkdir(cur, perm); err != nil && !errors.Is(err, os.ErrExist) {
			if info, statErr := root.Lstat(cur); statErr == nil && info.IsDir() {
				continue
			}
			return err
		}
	}
	return nil
}

func rootWriteFile(root *os.Root, rel string, data []byte, perm fs.FileMode) error {
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	return errors.Join(writeErr, f.Close())
}

func rootReadFile(root *os.Root, rel string) ([]byte, error) {
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}
