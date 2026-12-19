package gitrepo

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-billy/v5/osfs"
	git "github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage"
	"github.com/go-git/go-git/v5/storage/filesystem"
	udiff "github.com/go-git/go-git/v5/utils/diff"
	"github.com/sergi/go-diff/diffmatchpatch"
	"github.com/tidert/tidert/runtime/internal/platform/brand"
)

type noGitlinkStorer struct{ storage.Storer }

const (
	metaDir   = ".tide"
	gitSubdir = "git"
)

// WorkDir is the agent's ephemeral scratch folder inside a session workdir. An
// agent (and its sub-agents, which share the workdir) works here on anything
// that must NOT become part of the app being built: a React preview's source
// tree and node_modules, temporary files, test builds. It is excluded from
// change tracking, from the bundle view, and from publication (hub and
// production) - only what the agent copies OUT of it enters the app. Kept as an
// exported constant so every layer that must ignore it references one name.
const WorkDir = ".tide-work"

type Repo struct {
	mu      sync.Mutex
	workdir string
	gitDir  string
	// realGit is true when the Repo is backed by the workspace's own .git (a real
	// user repository) rather than the shadow ".tide/git" baseline store.
	realGit bool
	repo    *git.Repository
	wt      *git.Worktree
	origin  map[string]plumbing.Hash
}

const originFile = "tide-origin.json"

func gitDirOf(workdir string) string { return filepath.Join(workdir, metaDir, gitSubdir) }

func workdirHasContent(workdir string) bool {
	entries, err := os.ReadDir(workdir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if n := e.Name(); n != metaDir && n != ".git" {
			return true
		}
	}
	return false
}

func WorkdirHasContent(workdir string) bool { return workdirHasContent(workdir) }

func OpenIfNeeded(workdir string) (*Repo, error) {
	if !headExists(gitDirOf(workdir)) && !workdirHasContent(workdir) {
		return nil, nil
	}
	return Open(workdir)
}

func Open(workdir string) (*Repo, error) {
	gd := gitDirOf(workdir)
	// Single source of truth: when the workdir already IS a real git repo, back
	// the Repo with its actual .git so changes/diffs are computed against the
	// real HEAD. The shadow ".tide/git" baseline ("workspace start") is only
	// for scratch workdirs that have no git of their own — using it for a repo
	// that already has history made every file of a freshly-opened/cloned repo
	// show up as a pending insertion (the baseline was frozen while empty and
	// EnsureBaseline never re-syncs). Backing onto the real .git makes an
	// unmodified repo show zero pending changes, and EnsureBaseline becomes a
	// no-op (HEAD already exists) so no "baseline" commit ever pollutes history.
	if HasGitRepo(workdir) {
		gd = filepath.Join(workdir, ".git")
	}
	storer := noGitlinkStorer{filesystem.NewStorage(osfs.New(gd), cache.NewObjectLRU(512*1024))}
	wtfs := newPruningFS(osfs.New(workdir), workdir)

	var (
		repo *git.Repository
		err  error
	)
	if headExists(gd) {
		repo, err = git.Open(storer, wtfs)
	} else {
		if err = os.MkdirAll(gd, 0o755); err != nil {
			return nil, err
		}
		repo, err = git.Init(storer, wtfs)
	}
	if err != nil {
		return nil, err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, err
	}
	wt.Excludes = append(wt.Excludes,
		gitignore.ParsePattern(metaDir+"/", nil),
		gitignore.ParsePattern(".git/", nil),
		gitignore.ParsePattern(WorkDir+"/", nil),
		gitignore.ParsePattern(".tide-bin/", nil),
		gitignore.ParsePattern(".tide-data/", nil),
	)
	for _, d := range []string{
		"node_modules/", ".pnpm-store/", ".yarn/", "bower_components/",
		".next/", ".nuxt/", ".svelte-kit/", ".angular/", ".astro/",
		".turbo/", ".parcel-cache/", ".vite/",
		"__pycache__/", ".venv/", "venv/", ".pytest_cache/", ".mypy_cache/",
		".ruff_cache/", ".tox/", ".ipynb_checkpoints/",
		".gradle/",
		"vendor/", ".bundle/",
		".dart_tool/",
		"_build/", ".elixir_ls/",
		".stack-work/", "dist-newstyle/",
		".terraform/", "coverage/", ".nyc_output/",
	} {
		wt.Excludes = append(wt.Excludes, gitignore.ParsePattern(d, nil))
	}
	ensureExclude(gd)

	r := &Repo{workdir: workdir, gitDir: gd, realGit: HasGitRepo(workdir), repo: repo, wt: wt, origin: map[string]plumbing.Hash{}}
	r.loadOrigin()
	return r, nil
}

func (r *Repo) originFilePath() string { return filepath.Join(r.gitDir, originFile) }

func (r *Repo) loadOrigin() {
	b, err := os.ReadFile(r.originFilePath())
	if err != nil {
		return
	}
	var m map[string]string
	if json.Unmarshal(b, &m) != nil {
		return
	}
	for p, h := range m {
		r.origin[p] = plumbing.NewHash(h)
	}
}

func (r *Repo) saveOriginLocked() {
	m := make(map[string]string, len(r.origin))
	for p, h := range r.origin {
		m[p] = h.String()
	}
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	tmp := r.originFilePath() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) != nil {
		return
	}
	_ = os.Rename(tmp, r.originFilePath())
}

func (r *Repo) writeBlobLocked(content string) (plumbing.Hash, error) {
	obj := r.repo.Storer.NewEncodedObject()
	obj.SetType(plumbing.BlobObject)
	w, err := obj.Writer()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	if _, err := w.Write([]byte(content)); err != nil {
		_ = w.Close()
		return plumbing.ZeroHash, err
	}
	if err := w.Close(); err != nil {
		return plumbing.ZeroHash, err
	}
	return r.repo.Storer.SetEncodedObject(obj)
}

const maxInlineDiffBytes = 2 * 1024 * 1024

func isMinifiedGiantLine(s string) bool {
	return len(s) > 256*1024 && strings.Count(s, "\n") < 25
}

func readBoundedWorktreeFile(abs string) (content string, isBin bool, tooLarge bool, err error) {
	fi, err := os.Lstat(abs)
	if err != nil {
		return "", false, false, err
	}
	if !fi.Mode().IsRegular() {
		return "", false, false, nil
	}
	f, err := os.Open(abs)
	if err != nil {
		return "", false, false, err
	}
	defer f.Close()

	var sniff [8000]byte
	n, rerr := io.ReadFull(f, sniff[:])
	if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
		return "", false, false, rerr
	}
	if bytes.IndexByte(sniff[:n], 0) >= 0 {
		return "", true, false, nil
	}
	if fi.Size() > maxInlineDiffBytes {
		return "", false, true, nil
	}
	if int64(n) == fi.Size() {
		s := string(sniff[:n])
		if isMinifiedGiantLine(s) {
			return "", false, true, nil
		}
		return s, false, false, nil
	}
	rest, err := io.ReadAll(io.LimitReader(f, maxInlineDiffBytes+1))
	if err != nil {
		return "", false, false, err
	}
	var buf strings.Builder
	buf.Grow(n + len(rest))
	buf.Write(sniff[:n])
	buf.Write(rest)
	s := buf.String()
	if isMinifiedGiantLine(s) {
		return "", false, true, nil
	}
	return s, false, false, nil
}

func readBoundedReader(rd io.Reader, size int64) (content string, isBin bool, tooLarge bool, err error) {
	var sniff [8000]byte
	n, rerr := io.ReadFull(rd, sniff[:])
	if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
		return "", false, false, rerr
	}
	if bytes.IndexByte(sniff[:n], 0) >= 0 {
		return "", true, false, nil
	}
	if size > maxInlineDiffBytes {
		return "", false, true, nil
	}
	rest, err := io.ReadAll(io.LimitReader(rd, maxInlineDiffBytes+1))
	if err != nil {
		return "", false, false, err
	}
	if int64(n+len(rest)) > maxInlineDiffBytes {
		return "", false, true, nil
	}
	var buf strings.Builder
	buf.Grow(n + len(rest))
	buf.Write(sniff[:n])
	buf.Write(rest)
	s := buf.String()
	if isMinifiedGiantLine(s) {
		return "", false, true, nil
	}
	return s, false, false, nil
}

func (r *Repo) blobContentLocked(h plumbing.Hash) (string, error) {
	blob, err := r.repo.BlobObject(h)
	if err != nil {
		return "", err
	}
	rd, err := blob.Reader()
	if err != nil {
		return "", err
	}
	defer rd.Close()
	s, isBin, tooLarge, err := readBoundedReader(rd, blob.Size)
	if err != nil || isBin || tooLarge {
		return "", err
	}
	return s, nil
}

func (r *Repo) captureOriginIfNotAtHeadLocked(rel string, knownNotAtHead bool) {
	if _, ok := r.origin[rel]; ok {
		return
	}
	if !knownNotAtHead {
		if atHead, err := r.headPathExists(rel); err != nil || atHead {
			return
		}
	}
	content, isBin, tooLarge, err := readBoundedWorktreeFile(filepath.Join(r.workdir, filepath.FromSlash(rel)))
	if err != nil || isBin || tooLarge {
		return
	}
	h, err := r.writeBlobLocked(content)
	if err != nil {
		return
	}
	r.origin[rel] = h
	r.saveOriginLocked()
}

func (r *Repo) captureOriginLocked(rel string) {
	r.captureOriginIfNotAtHeadLocked(rel, false)
}

func (r *Repo) diffBaselineLocked(rel, newContent string) (string, error) {
	head, atHead, err := r.headBlobExists(rel)
	if err != nil {
		return "", err
	}
	if atHead {
		return head, nil
	}
	r.captureOriginLocked(rel)
	h, ok := r.origin[rel]
	if !ok {
		return "", nil
	}
	origin, err := r.blobContentLocked(h)
	if err != nil || newContent == origin {
		return "", nil
	}
	return origin, nil
}

func (r *Repo) pruneCommittedOriginLocked() {
	changed := false
	for rel := range r.origin {
		if atHead, err := r.headPathExists(rel); err == nil && atHead {
			delete(r.origin, rel)
			changed = true
		}
	}
	if changed {
		r.saveOriginLocked()
	}
}

func ensureExclude(gitDir string) {
	info := filepath.Join(gitDir, "info")
	if err := os.MkdirAll(info, 0o755); err != nil {
		return
	}
	p := filepath.Join(info, "exclude")
	if _, err := os.Stat(p); err == nil {
		return
	}
	_ = os.WriteFile(p, []byte(".git/\n"+metaDir+"/\n"), 0o644)
}

func headExists(gitDir string) bool {
	_, err := os.Stat(filepath.Join(gitDir, "HEAD"))
	return err == nil
}

func (r *Repo) EnsureBaseline() (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, err := r.repo.Head(); err == nil {
		return false, nil
	} else if !errors.Is(err, plumbing.ErrReferenceNotFound) {
		return false, err
	}
	// Never write a synthetic "baseline" commit into a real user repo: it would
	// land in the actual git history (and become the first pushed commit,
	// swallowing the agent's own commit message). For a fresh real repo with no
	// HEAD yet, the diff is computed against the empty tree (every file shows as
	// pending, which is correct), and the agent's first real commit is untouched.
	// The synthetic baseline is only for the shadow ".tide/git" scratch store.
	if r.realGit {
		return false, nil
	}
	if err := r.stageAllOnePassLocked(); err != nil {
		return false, err
	}
	_, err := r.commit("baseline: workspace start")
	return true, err
}

func (r *Repo) stageAllOnePassLocked() error {
	st, err := r.wt.Status()
	if err != nil {
		return err
	}
	idx, err := r.repo.Storer.Index()
	if err != nil {
		idx = &index.Index{Version: 2}
	}
	if idx.Version == 0 {
		idx.Version = 2
	}
	for p, s := range st {
		if skipPath(p) {
			continue
		}
		rel := filepath.ToSlash(p)
		if s.Worktree == git.Deleted {
			_, _ = idx.Remove(rel)
			continue
		}
		ent, err := r.indexEntryForLocked(rel)
		if err != nil {
			return err
		}
		if ent == nil {
			continue
		}
		upsertIndexEntry(idx, ent)
	}
	sort.Slice(idx.Entries, func(i, j int) bool { return idx.Entries[i].Name < idx.Entries[j].Name })
	return r.repo.Storer.SetIndex(idx)
}

func (r *Repo) indexEntryForLocked(rel string) (*index.Entry, error) {
	abs := filepath.Join(r.workdir, filepath.FromSlash(rel))
	info, err := os.Lstat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if info.IsDir() {
		return nil, nil
	}
	mode, err := filemode.NewFromOSFileMode(info.Mode())
	if err != nil {
		return nil, err
	}
	var content string
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(abs)
		if err != nil {
			return nil, err
		}
		content = target
	} else {
		b, err := os.ReadFile(abs)
		if err != nil {
			return nil, err
		}
		content = string(b)
	}
	h, err := r.writeBlobLocked(content)
	if err != nil {
		return nil, err
	}
	return &index.Entry{
		Name:       rel,
		Hash:       h,
		Mode:       mode,
		Size:       uint32(len(content)),
		ModifiedAt: info.ModTime(),
	}, nil
}

func upsertIndexEntry(idx *index.Index, ent *index.Entry) {
	for i := range idx.Entries {
		if idx.Entries[i].Name == ent.Name {
			idx.Entries[i] = ent
			return
		}
	}
	idx.Entries = append(idx.Entries, ent)
}

func (r *Repo) commit(msg string) (plumbing.Hash, error) {
	return r.wt.Commit(msg, &git.CommitOptions{
		AllowEmptyCommits: true,
		Author:            signature(),
	})
}

func signature() *object.Signature {
	name, email := brand.GitAuthor()
	return &object.Signature{Name: name, Email: email, When: time.Now()}
}

type Change struct {
	Path   string `json:"path"`
	Status string `json:"status"`
	Staged bool   `json:"staged"`
}

// OwnRepo reports whether the workspace is the user's own Git repository, where
// pending changes may include edits the agent never made.
func (r *Repo) OwnRepo() bool { return r.realGit }

func (r *Repo) Changes() ([]Change, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if fast, ok := fastGitChanges(r.gitDir, r.workdir); ok {
		for _, c := range fast {
			if c.Status == "added" {
				r.captureOriginLocked(c.Path)
			}
		}
		return fast, nil
	}
	st, err := r.wt.Status()
	if err != nil {
		return nil, err
	}
	out := make([]Change, 0, len(st))
	for p, s := range st {
		if skipPath(p) {
			continue
		}
		code := s.Worktree
		if code == git.Unmodified {
			code = s.Staging
		}
		if code == git.Unmodified {
			continue
		}
		rel := filepath.ToSlash(p)
		status := statusName(code)
		if status == "added" {
			r.captureOriginLocked(rel)
		}
		staged := s.Staging != git.Unmodified && s.Worktree == git.Unmodified
		out = append(out, Change{Path: rel, Status: status, Staged: staged})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (r *Repo) Stage(paths []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range paths {
		if err := r.wt.AddWithOptions(&git.AddOptions{Path: filepath.ToSlash(p)}); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repo) StageAll() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stageAllOnePassLocked()
}

func (r *Repo) confineRelPath(raw string) (rel, abs string, err error) {
	clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(raw)))
	if clean == "" || clean == "." || filepath.IsAbs(raw) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", "", fmt.Errorf("path %q escapes workdir", raw)
	}
	if skipPath(clean) || clean == ".appdb" || strings.HasPrefix(clean, ".appdb/") {
		return "", "", fmt.Errorf("path %q is internal", raw)
	}
	wdAbs, err := filepath.Abs(r.workdir)
	if err != nil {
		return "", "", err
	}
	wdReal := wdAbs
	if real, rerr := filepath.EvalSymlinks(wdAbs); rerr == nil {
		wdReal = real
	}
	target := filepath.Join(wdReal, filepath.FromSlash(clean))
	sep := string(filepath.Separator)
	if target != wdReal && !strings.HasPrefix(target, wdReal+sep) {
		return "", "", fmt.Errorf("path %q escapes workdir", raw)
	}
	cur := wdReal
	for _, seg := range strings.Split(clean, "/") {
		cur = filepath.Join(cur, seg)
		if fi, lerr := os.Lstat(cur); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return "", "", fmt.Errorf("symlink %q not allowed in workspace path", raw)
		}
	}
	return clean, target, nil
}

func atomicWriteRegular(abs string, data []byte, perm os.FileMode) error {
	if fi, err := os.Lstat(abs); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to overwrite symlink %q", abs)
	}
	dir := filepath.Dir(abs)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".restore-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, abs)
}

func (r *Repo) Restore(paths []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	originDirty := false
	for _, p := range paths {
		rel, abs, cerr := r.confineRelPath(p)
		if cerr != nil {
			return cerr
		}
		if _, ok := r.origin[rel]; ok {
			delete(r.origin, rel)
			originDirty = true
		}
		content, atHead, err := r.headBlobExists(rel)
		if err != nil {
			return err
		}
		if atHead {
			if err := atomicWriteRegular(abs, []byte(content), 0o644); err != nil {
				return err
			}
			if err := r.wt.AddWithOptions(&git.AddOptions{Path: rel}); err != nil {
				return err
			}
		} else {
			if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
				return err
			}
			if err := r.removeFromIndex(rel); err != nil {
				return err
			}
		}
	}
	if originDirty {
		r.saveOriginLocked()
	}
	return nil
}

func (r *Repo) removeFromIndex(rel string) error {
	idx, err := r.repo.Storer.Index()
	if err != nil {
		return err
	}
	if _, err := idx.Remove(rel); err != nil {
		if errors.Is(err, index.ErrEntryNotFound) {
			return nil
		}
		return err
	}
	return r.repo.Storer.SetIndex(idx)
}

func (r *Repo) headPathExists(path string) (bool, error) {
	if exists, ok := fastGitHeadPathExists(r.gitDir, path); ok {
		return exists, nil
	}
	ref, err := r.repo.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	commit, err := r.repo.CommitObject(ref.Hash())
	if err != nil {
		return false, err
	}
	_, err = commit.File(filepath.ToSlash(path))
	if errors.Is(err, object.ErrFileNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (r *Repo) headBlobBoundedLocked(path string) (content string, exists bool, isBin bool, tooLarge bool, err error) {
	if c, ex, binFlag, largeFlag, ok := fastGitHeadBlob(r.gitDir, path); ok {
		return c, ex, binFlag, largeFlag, nil
	}
	ref, err := r.repo.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return "", false, false, false, nil
	}
	if err != nil {
		return "", false, false, false, err
	}
	commit, err := r.repo.CommitObject(ref.Hash())
	if err != nil {
		return "", false, false, false, err
	}
	f, err := commit.File(filepath.ToSlash(path))
	if errors.Is(err, object.ErrFileNotFound) {
		return "", false, false, false, nil
	}
	if err != nil {
		return "", false, false, false, err
	}
	rd, err := f.Blob.Reader()
	if err != nil {
		return "", false, false, false, err
	}
	defer rd.Close()
	c, binFlag, largeFlag, rerr := readBoundedReader(rd, f.Blob.Size)
	if rerr != nil {
		return "", false, false, false, rerr
	}
	return c, true, binFlag, largeFlag, nil
}

func (r *Repo) headBlobExists(path string) (content string, exists bool, err error) {
	ref, err := r.repo.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	commit, err := r.repo.CommitObject(ref.Hash())
	if err != nil {
		return "", false, err
	}
	f, err := commit.File(filepath.ToSlash(path))
	if errors.Is(err, object.ErrFileNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	c, cerr := f.Contents()
	return c, true, cerr
}

func skipPath(p string) bool {
	p = filepath.ToSlash(p)
	return p == metaDir || strings.HasPrefix(p, metaDir+"/") ||
		p == ".git" || strings.HasPrefix(p, ".git/") ||
		p == WorkDir || strings.HasPrefix(p, WorkDir+"/") ||
		p == ".tide-bin" || strings.HasPrefix(p, ".tide-bin/") ||
		p == ".tide-data" || strings.HasPrefix(p, ".tide-data/")
}

func statusName(c git.StatusCode) string {
	switch c {
	case git.Untracked, git.Added:
		return "added"
	case git.Modified:
		return "modified"
	case git.Deleted:
		return "deleted"
	case git.Renamed:
		return "renamed"
	case git.Copied:
		return "copied"
	default:
		return "modified"
	}
}

func (r *Repo) FileDiff(path string) (unified string, insertions, deletions int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	unified, _, _, insertions, deletions, err = r.fileDiffLocked(path)
	return unified, insertions, deletions, err
}

func (r *Repo) fileDiffLocked(path string) (unified, oldContent, newContent string, insertions, deletions int, err error) {
	rel, abs, cerr := r.confineRelPath(path)
	if cerr != nil {
		return "", "", "", 0, 0, cerr
	}
	var newBin, newLarge bool
	if content, isBin, tooLarge, rerr := readBoundedWorktreeFile(abs); rerr == nil {
		newContent = content
		newBin = isBin
		newLarge = tooLarge
	}
	if newBin {
		return "Binary files differ\n", "", "", 0, 0, nil
	}
	if newLarge {
		return "Large or minified file omitted from inline diff\n", "", "", 0, 0, nil
	}
	headContent, atHead, oldBin, oldLarge, herr := r.headBlobBoundedLocked(rel)
	if herr != nil {
		return "", "", "", 0, 0, herr
	}
	if oldBin {
		return "Binary files differ\n", "", "", 0, 0, nil
	}
	if oldLarge {
		return "Large or minified file omitted from inline diff\n", "", "", 0, 0, nil
	}
	if atHead {
		oldContent = headContent
	} else {
		r.captureOriginIfNotAtHeadLocked(rel, true)
		if h, ok := r.origin[rel]; ok {
			if origin, oerr := r.blobContentLocked(h); oerr == nil && newContent != origin {
				oldContent = origin
			}
		}
	}
	if isBinary(oldContent) || isBinary(newContent) {
		return "Binary files differ\n", oldContent, newContent, 0, 0, nil
	}
	diffs := computeLineDiffs(oldContent, newContent)
	insertions, deletions = countLines(diffs)
	unified, err = encodeUnified(rel, oldContent, newContent, diffs)
	return unified, oldContent, newContent, insertions, deletions, err
}

type Revision struct {
	Revision   int    `json:"revision"`
	Message    string `json:"message"`
	ApprovedAt int64  `json:"approved_at"`
	ApprovedBy string `json:"approved_by"`
	InsDelta   int    `json:"tokens_delta_ins"`
	DelDelta   int    `json:"tokens_delta_del"`
	Bytes      int    `json:"bytes"`
}

func (r *Repo) History(path string) ([]Revision, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rel := filepath.ToSlash(path)
	ref, err := r.repo.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return []Revision{}, nil
	}
	if err != nil {
		return nil, err
	}
	iter, err := r.repo.Log(&git.LogOptions{From: ref.Hash(), FileName: &rel, Order: git.LogOrderCommitterTime})
	if err != nil {
		return nil, err
	}
	var commits []*object.Commit
	if err := iter.ForEach(func(c *object.Commit) error { commits = append(commits, c); return nil }); err != nil {
		return nil, err
	}
	out := make([]Revision, 0, len(commits))
	prev := ""
	for i := len(commits) - 1; i >= 0; i-- {
		content := fileAtCommit(commits[i], rel)
		ins, del := 0, 0
		if !isBinary(prev) && !isBinary(content) {
			ins, del = countLines(udiff.Do(prev, content))
		}
		out = append(out, Revision{
			Revision:   len(out) + 1,
			Message:    strings.TrimSpace(commits[i].Message),
			ApprovedAt: commits[i].Committer.When.Unix(),
			ApprovedBy: "user",
			InsDelta:   ins,
			DelDelta:   del,
			Bytes:      len(content),
		})
		prev = content
	}
	return out, nil
}

func (r *Repo) RestoreRevision(path string, revision int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if revision < 1 {
		return fmt.Errorf("invalid revision %d", revision)
	}
	rel, abs, cerr := r.confineRelPath(path)
	if cerr != nil {
		return cerr
	}
	ref, err := r.repo.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return fmt.Errorf("no history for %s", rel)
	}
	if err != nil {
		return err
	}
	iter, err := r.repo.Log(&git.LogOptions{From: ref.Hash(), FileName: &rel, Order: git.LogOrderCommitterTime})
	if err != nil {
		return err
	}
	var commits []*object.Commit
	if err := iter.ForEach(func(c *object.Commit) error { commits = append(commits, c); return nil }); err != nil {
		return err
	}
	if revision > len(commits) {
		return fmt.Errorf("revision %d out of range (have %d)", revision, len(commits))
	}
	content := fileAtCommit(commits[len(commits)-revision], rel)
	return atomicWriteRegular(abs, []byte(content), 0o644)
}

type Commit struct {
	Sha        string   `json:"sha"`
	Message    string   `json:"message"`
	ApprovedAt int64    `json:"approved_at"`
	ApprovedBy string   `json:"approved_by"`
	Files      []string `json:"files"`
}

func (r *Repo) Log() ([]Commit, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ref, err := r.repo.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return []Commit{}, nil
	}
	if err != nil {
		return nil, err
	}
	iter, err := r.repo.Log(&git.LogOptions{From: ref.Hash(), Order: git.LogOrderCommitterTime})
	if err != nil {
		return nil, err
	}
	out := []Commit{}
	if err := iter.ForEach(func(c *object.Commit) error {
		files, ferr := commitFiles(c)
		if ferr != nil {
			return ferr
		}
		out = append(out, Commit{
			Sha:        c.Hash.String(),
			Message:    strings.TrimSpace(c.Message),
			ApprovedAt: c.Committer.When.Unix(),
			ApprovedBy: "user",
			Files:      files,
		})
		return nil
	}); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Repo) HeadSHA() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if sha, unborn, ok := fastGitHeadSHA(r.gitDir); ok {
		if unborn {
			return "", nil
		}
		return sha, nil
	}
	ref, err := r.repo.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return ref.Hash().String(), nil
}

func commitFiles(c *object.Commit) ([]string, error) {
	cur, err := c.Tree()
	if err != nil {
		return nil, err
	}
	files := []string{}
	if c.NumParents() == 0 {
		if err := cur.Files().ForEach(func(f *object.File) error {
			if !skipPath(f.Name) {
				files = append(files, f.Name)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		sort.Strings(files)
		return files, nil
	}
	parent, err := c.Parent(0)
	if err != nil {
		return nil, err
	}
	ptree, err := parent.Tree()
	if err != nil {
		return nil, err
	}
	changes, err := ptree.Diff(cur)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, ch := range changes {
		name := ch.To.Name
		if name == "" {
			name = ch.From.Name
		}
		if name == "" || skipPath(name) || seen[name] {
			continue
		}
		seen[name] = true
		files = append(files, name)
	}
	sort.Strings(files)
	return files, nil
}

func (r *Repo) RestoreCommit(sha string, paths []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, err := r.repo.CommitObject(plumbing.NewHash(sha))
	if err != nil {
		return fmt.Errorf("commit %s: %w", sha, err)
	}
	if len(paths) == 0 {
		if paths, err = commitFiles(c); err != nil {
			return err
		}
	}
	for _, p := range paths {
		rel := filepath.ToSlash(p)
		if skipPath(rel) {
			continue
		}
		content := fileAtCommit(c, rel)
		abs := filepath.Join(r.workdir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func fileAtCommit(c *object.Commit, path string) string {
	f, err := c.File(path)
	if err != nil {
		return ""
	}
	s, err := f.Contents()
	if err != nil {
		return ""
	}
	return s
}

func isBinary(s string) bool {
	n := len(s)
	if n > 8000 {
		n = 8000
	}
	return strings.IndexByte(s[:n], 0) >= 0
}

func countLines(diffs []diffmatchpatch.Diff) (ins, del int) {
	for _, d := range diffs {
		if d.Text == "" {
			continue
		}
		n := strings.Count(d.Text, "\n")
		if !strings.HasSuffix(d.Text, "\n") {
			n++
		}
		switch d.Type {
		case diffmatchpatch.DiffInsert:
			ins += n
		case diffmatchpatch.DiffDelete:
			del += n
		}
	}
	return ins, del
}

var ErrNothingStaged = errors.New("nothing approved to commit")

func (r *Repo) Commit(message string, paths []string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range paths {
		if err := r.wt.AddWithOptions(&git.AddOptions{Path: filepath.ToSlash(p)}); err != nil {
			return "", err
		}
	}
	staged, err := r.hasStagedLocked()
	if err != nil {
		return "", err
	}
	if !staged {
		return "", ErrNothingStaged
	}
	if message == "" {
		message = "validate workspace changes"
	}
	h, err := r.commit(message)
	if err != nil {
		return "", err
	}
	r.pruneCommittedOriginLocked()
	return h.String(), nil
}

func (r *Repo) hasStagedLocked() (bool, error) {
	st, err := r.wt.Status()
	if err != nil {
		return false, err
	}
	for p, s := range st {
		if skipPath(p) {
			continue
		}
		if s.Staging != git.Unmodified && s.Staging != git.Untracked {
			return true, nil
		}
	}
	return false, nil
}

func (r *Repo) PushToRemote(remoteURL, token, branch string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if branch == "" {
		branch = "main"
	}
	_ = r.repo.DeleteRemote("github")
	if _, err := r.repo.CreateRemote(&gitconfig.RemoteConfig{
		Name: "github",
		URLs: []string{remoteURL},
	}); err != nil {
		return err
	}
	head, err := r.repo.Head()
	if err != nil {
		return err
	}
	spec := gitconfig.RefSpec(fmt.Sprintf("%s:refs/heads/%s", head.Name(), branch))
	err = r.repo.Push(&git.PushOptions{
		RemoteName: "github",
		RefSpecs:   []gitconfig.RefSpec{spec},
		Auth:       &githttp.BasicAuth{Username: "x-access-token", Password: token},
		Force:      false,
	})
	if errors.Is(err, git.NoErrAlreadyUpToDate) {
		return nil
	}
	return err
}
