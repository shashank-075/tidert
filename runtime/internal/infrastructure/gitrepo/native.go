package gitrepo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
	"github.com/go-git/go-git/v5/plumbing/object"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/tidert/tidert/runtime/internal/platform/brand"
)

var ErrWorkdirNotEmpty = errors.New("gitrepo: workspace is not empty")

var ErrNoNativeRepo = errors.New("gitrepo: workspace has no git repository")

func nativeAuth(token string) *githttp.BasicAuth {
	if token == "" {
		return nil
	}
	return &githttp.BasicAuth{Username: "x-access-token", Password: token}
}

func nativeOpen(workdir string) (*git.Repository, *git.Worktree, error) {
	repo, err := git.PlainOpen(workdir)
	if err != nil {
		return nil, nil, ErrNoNativeRepo
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, nil, err
	}
	wt.Excludes = append(wt.Excludes, gitignore.ParsePattern(metaDir+"/", nil))
	return repo, wt, nil
}

func NativeOrigin(workdir string) string {
	repo, err := git.PlainOpen(workdir)
	if err != nil {
		return ""
	}
	rem, err := repo.Remote("origin")
	if err != nil {
		return ""
	}
	urls := rem.Config().URLs
	if len(urls) == 0 {
		return ""
	}
	return urls[0]
}

// HasGitRepo reports whether the workdir already contains a git repository.
func HasGitRepo(workdir string) bool {
	_, err := os.Stat(filepath.Join(workdir, ".git"))
	return err == nil
}

// NativeSetOrigin points the existing repo's "origin" remote at remoteURL,
// creating it if absent or replacing it if the URL differs. Used when the
// workspace already has local history and the user connects GitHub afterward:
// InitRepo refuses a pre-existing repo, so we attach the remote here instead,
// which is what lets those local commits finally push.
func NativeSetOrigin(workdir, remoteURL string) error {
	repo, err := git.PlainOpen(workdir)
	if err != nil {
		return err
	}
	if rem, rerr := repo.Remote("origin"); rerr == nil {
		urls := rem.Config().URLs
		if len(urls) == 1 && urls[0] == remoteURL {
			return nil // already correct — nothing to do
		}
		if derr := repo.DeleteRemote("origin"); derr != nil {
			return derr
		}
	}
	_, err = repo.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{remoteURL}})
	return err
}

func CloneRepo(ctx context.Context, workdir, remoteURL, branch, token string, replace bool) (string, string, error) {
	if replace {
		if err := clearForClone(workdir); err != nil {
			return "", "", err
		}
	}
	if _, err := os.Stat(filepath.Join(workdir, ".git")); err == nil {
		return "", "", fmt.Errorf("%w: a git repository already exists", ErrWorkdirNotEmpty)
	}
	if workdirHasContent(workdir) {
		return "", "", fmt.Errorf("%w: it already contains files", ErrWorkdirNotEmpty)
	}
	opts := &git.CloneOptions{URL: remoteURL}
	if a := nativeAuth(token); a != nil {
		opts.Auth = a
	}
	if branch != "" {
		opts.ReferenceName = plumbing.NewBranchReferenceName(branch)
		opts.SingleBranch = true
	}
	repo, err := git.PlainCloneContext(ctx, workdir, false, opts)
	if err != nil {
		return "", "", err
	}
	info := filepath.Join(workdir, ".git", "info")
	if err := os.MkdirAll(info, 0o755); err == nil {
		_ = os.WriteFile(filepath.Join(info, "exclude"), []byte(metaDir+"/\n"), 0o644)
	}
	head, err := repo.Head()
	if err != nil {
		return "", "", err
	}
	return head.Name().Short(), head.Hash().String(), nil
}

func clearForClone(workdir string) error {
	entries, err := os.ReadDir(workdir)
	if err != nil {
		return err
	}
	aside := filepath.Join(workdir, metaDir, "replaced", time.Now().UTC().Format("20060102-150405.000000000"))
	for _, e := range entries {
		if e.Name() == metaDir {
			continue
		}
		if err := os.MkdirAll(aside, 0o755); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(workdir, e.Name()), filepath.Join(aside, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

func InitRepo(workdir, remoteURL, branch string) error {
	if _, err := os.Stat(filepath.Join(workdir, ".git")); err == nil {
		return fmt.Errorf("%w: a git repository already exists", ErrWorkdirNotEmpty)
	}
	if branch == "" {
		branch = "main"
	}
	repo, err := git.PlainInitWithOptions(workdir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.NewBranchReferenceName(branch)},
	})
	if err != nil {
		return err
	}
	if _, err := repo.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{remoteURL}}); err != nil {
		return err
	}
	info := filepath.Join(workdir, ".git", "info")
	if err := os.MkdirAll(info, 0o755); err == nil {
		_ = os.WriteFile(filepath.Join(info, "exclude"), []byte(metaDir+"/\n"), 0o644)
	}
	return nil
}

func NativeStatus(workdir string) (uncommitted int, head string, err error) {
	gitDir := filepath.Join(workdir, ".git")
	if !HasGitRepo(workdir) {
		return 0, "", ErrNoNativeRepo
	}
	if ch, ok := fastGitChanges(gitDir, workdir); ok {
		if sha, unborn, hok := fastGitHeadSHA(gitDir); hok {
			if !unborn {
				head = sha
			}
			return len(ch), head, nil
		}
	}
	repo, wt, err := nativeOpen(workdir)
	if err != nil {
		return 0, "", err
	}
	st, err := wt.Status()
	if err != nil {
		return 0, "", err
	}
	for _, s := range st {
		if s.Worktree != git.Unmodified || s.Staging != git.Unmodified {
			uncommitted++
		}
	}
	if h, herr := repo.Head(); herr == nil {
		head = h.Hash().String()
	}
	return uncommitted, head, nil
}

func NativeSync(ctx context.Context, workdir, token, message, authorName, authorEmail, branch string) (string, bool, error) {
	repo, wt, err := nativeOpen(workdir)
	if err != nil {
		return "", false, err
	}
	st, err := wt.Status()
	if err != nil {
		return "", false, err
	}
	committed := false
	if !st.IsClean() {
		if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
			return "", false, err
		}
		defaultName, defaultEmail := brand.GitAuthor()
		if authorName == "" {
			authorName = defaultName
		}
		if authorEmail == "" {
			authorEmail = defaultEmail
		}
		sig := &object.Signature{Name: authorName, Email: authorEmail, When: time.Now()}
		if _, err := wt.Commit(message, &git.CommitOptions{Author: sig}); err != nil {
			return "", false, err
		}
		committed = true
	}
	pushOpts := &git.PushOptions{RemoteName: "origin"}
	if branch != "" {
		spec := config.RefSpec("refs/heads/" + branch + ":refs/heads/" + branch)
		pushOpts.RefSpecs = []config.RefSpec{spec}
	}
	if a := nativeAuth(token); a != nil {
		pushOpts.Auth = a
	}
	if err := repo.PushContext(ctx, pushOpts); err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return "", committed, err
	}
	head, err := repo.Head()
	if err != nil {
		return "", committed, err
	}
	return head.Hash().String(), committed, nil
}

func NativePull(ctx context.Context, workdir, token string) (string, bool, error) {
	repo, wt, err := nativeOpen(workdir)
	if err != nil {
		return "", false, err
	}
	opts := &git.PullOptions{RemoteName: "origin"}
	if a := nativeAuth(token); a != nil {
		opts.Auth = a
	}
	updated := true
	if err := wt.PullContext(ctx, opts); err != nil {
		if !errors.Is(err, git.NoErrAlreadyUpToDate) {
			return "", false, err
		}
		updated = false
	}
	head, err := repo.Head()
	if err != nil {
		return "", updated, err
	}
	return head.Hash().String(), updated, nil
}
