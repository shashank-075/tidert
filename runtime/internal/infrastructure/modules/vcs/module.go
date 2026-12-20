// Package vcs exposes native agent tools for autonomous source control on the
// GitHub repository already connected to the workspace: create a branch, commit
// and push, and open a pull request — so a coding agent can take a change all
// the way to a reviewable PR without the user clicking through the workspace UI.
//
// It reuses the workspace's EXISTING, persisted GitHub auth: the token is
// resolved server-side (per-user, refresh-on-read) by a closure injected via
// Setup. The model never sees the
// token. Git plumbing (branch/commit/push) runs on the session workdir through
// the shared gitrepo package; the PR call is a closure the daemon owns. Nothing
// here modifies the existing GitHub endpoints, gitrepo functions, or auth.
package vcs

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"sync"

	"github.com/tidert/tidert/runtime/internal/application/workdir"
	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/gitrepo"
	bashmod "github.com/tidert/tidert/runtime/internal/infrastructure/modules/bash"
	"github.com/tidert/tidert/runtime/pkg/module"
)

func init() {
	gitrepo.CommandRunner = func(ctx context.Context, workdir string, network bool, args, env []string) (*exec.Cmd, func(), error) {
		return bashmod.SandboxedCommand(ctx, workdir, nil, network, "git", args, env)
	}
}

// RepoInfo describes the GitHub repository a workspace is bound to.
type RepoInfo struct {
	FullName string // "owner/repo"
	URL      string
	Branch   string // the repo's default/base branch
}

// Resolvers are injected by the daemon at boot (it owns GitHub auth + API).
type Resolvers struct {
	// Token returns the persisted GitHub access token for a user (refresh-on-read
	// handled by the daemon). Empty token + nil error means "not connected".
	Token func(ctx context.Context, userID string) (string, error)
	// RepoLink returns the repo a workdir is bound to (from .tide/github.json).
	RepoLink func(workdir string) (RepoInfo, bool)
	// OpenPR opens a pull request and returns its URL and number.
	OpenPR func(ctx context.Context, token, fullName, head, base, title, body string) (url string, number int, err error)
	// LinkRepo binds the workspace to a GitHub repo (creating it when create is
	// true), guaranteeing a local repo + "origin" remote so a later commit_push
	// can push. Lets the coding agent finish the whole flow itself instead of
	// dead-ending on "link a repo in the UI".
	LinkRepo func(ctx context.Context, workdir, userID, repo string, create, private bool) (RepoInfo, error)
}

var (
	setupMu   sync.Mutex
	resolvers Resolvers
)

// Setup wires the daemon-owned GitHub helpers. Called once at daemon boot.
func Setup(r Resolvers) {
	setupMu.Lock()
	defer setupMu.Unlock()
	resolvers = r
}

func current() Resolvers {
	setupMu.Lock()
	defer setupMu.Unlock()
	return resolvers
}

type Module struct {
	module.Base
}

func New() *Module {
	m := &Module{}
	m.Base = module.Base{
		ID:          "vcs",
		Version:     "1.0.0",
		Description: "Source control on the connected GitHub repo: branch, commit, push, open a pull request.",
		SupportedPlatforms: []domainmodule.Platform{
			domainmodule.PlatformLinux, domainmodule.PlatformMacOS, domainmodule.PlatformWindows,
		},
	}
	m.RegisterTool(module.Tool{
		Name: "git_status",
		Description: "Report source-control state: github_connected (is the user's GitHub account connected), " +
			"repo_linked (is this workspace bound to a repo) + repo/url, remote_ready (is a git remote set), " +
			"is_git_repo, branch, and uncommitted count. Read-only. Check this BEFORE telling the user to connect " +
			"or link anything — it is the source of truth for whether a push can happen.",
		Params:    []tool.ParamSpec{},
		RiskLevel: tool.RiskLow, Tags: []string{"vcs"},
		CLILabel: "Git status",
		Handler:  m.status,
	})
	m.RegisterTool(module.Tool{
		Name: "create_branch",
		Description: "Create (or switch to) a git branch in the workspace, keeping your changes. " +
			"Always work on a NEW feature branch — never commit directly to the default branch.",
		Params: []tool.ParamSpec{
			{Name: "name", Type: "string", Description: "Branch name, e.g. feature/add-auth.", Required: true},
		},
		RiskLevel: tool.RiskLow, Tags: []string{"vcs"},
		CLILabel: "Create branch",
		Handler:  m.createBranch,
	})
	m.RegisterTool(module.Tool{
		Name: "link_repo",
		Description: "Bind this workspace to a GitHub repository so it can be pushed. Set create=true to make a NEW " +
			"repo (from `repo` as the name), or create=false to link an existing one (`repo` as \"owner/name\" or just " +
			"\"name\" for the connected account). Initializes the local repo and sets the remote if needed. Requires " +
			"the user's GitHub account to be connected (check git_status.github_connected). Do this yourself instead " +
			"of asking the user to click a button in the UI.",
		Params: []tool.ParamSpec{
			{Name: "repo", Type: "string", Description: "New repo name (create=true) or \"owner/name\"/\"name\" of an existing repo.", Required: true},
			{Name: "create", Type: "boolean", Description: "Create a new repository (default false = link existing).", Required: false},
			{Name: "private", Type: "boolean", Description: "When creating, make it private (default false).", Required: false},
		},
		RiskLevel: tool.RiskMedium, Tags: []string{"vcs"},
		CLILabel: "Link GitHub repo",
		Handler:  m.linkRepo,
	})
	m.RegisterTool(module.Tool{
		Name: "commit_push",
		Description: "Stage all changes, commit with the given message, and push the current branch to GitHub. " +
			"Uses the workspace's connected GitHub account. Returns the commit SHA.",
		Params: []tool.ParamSpec{
			{Name: "message", Type: "string", Description: "Commit message (imperative, concise).", Required: true},
		},
		RiskLevel: tool.RiskMedium, Tags: []string{"vcs"},
		CLILabel: "Commit & push",
		Handler:  m.commitPush,
	})
	m.RegisterTool(module.Tool{
		Name: "open_pr",
		Description: "Open a GitHub pull request from the current branch into the base branch (default: the repo's " +
			"default branch). Push the branch first (commit_push). Returns the PR URL.",
		Params: []tool.ParamSpec{
			{Name: "title", Type: "string", Description: "PR title.", Required: true},
			{Name: "body", Type: "string", Description: "PR description (markdown): what changed, why, how verified.", Required: false},
			{Name: "base", Type: "string", Description: "Base branch to merge into (default: repo default branch).", Required: false},
		},
		RiskLevel: tool.RiskMedium, Tags: []string{"vcs"},
		CLILabel: "Open pull request",
		Handler:  m.openPR,
	})
	m.RegisterTool(module.Tool{
		Name: "git",
		Description: "Run ANY git command in the workspace — full git: merge, rebase, resolve conflicts, stash, reset, " +
			"revert, cherry-pick, tag, switch, fetch, pull, log, diff, show, blame, and more. Pass argv as `args`, e.g. " +
			"[\"merge\",\"feature/x\"], [\"rebase\",\"main\"], [\"log\",\"--oneline\",\"-10\"], [\"diff\",\"HEAD~1\"]. Runs " +
			"against the workspace's own repository with the connected GitHub account for remote operations (you never " +
			"handle tokens). Use THIS instead of git in the shell. It cannot touch .tide/ (the daemon's internal " +
			"git/review store), and -C/--git-dir/--work-tree are rejected.",
		Params: []tool.ParamSpec{
			{Name: "args", Type: "array", Required: true,
				Description: "git arguments as a list, e.g. [\"status\"], [\"rebase\",\"main\"], [\"commit\",\"-m\",\"message\"].",
				Items:       &tool.ParamSpec{Type: "string"}},
		},
		RiskLevel: tool.RiskMedium, Tags: []string{"vcs"},
		CLILabel: "git",
		Handler:  m.gitCmd,
	})
	return m
}

func (m *Module) DynamicToolPrompts(domainmodule.PromptScope) map[string]string { return nil }

func (m *Module) PromptSections(domainmodule.PromptScope) []domainmodule.PromptSection {
	return []domainmodule.PromptSection{{
		Title: "Source control (autonomous PRs)",
		Content: "When the workspace is a connected GitHub repo, you can take a change all the way to a " +
			"reviewable pull request yourself: `vcs.create_branch` (always a NEW feature branch — never commit " +
			"to the default branch), make and verify your edits, `vcs.commit_push`, then `vcs.open_pr` with a clear " +
			"title and a body covering what changed, why, and how you verified it. Return the PR link. Use " +
			"`vcs.git_status` FIRST: it reports github_connected, repo_linked and remote_ready, the source of truth for whether a push can happen. If GitHub is connected but the workspace is not repo_linked, call `vcs.link_repo` yourself (create=true for a new repo) instead of asking the user to click a button. Prefer these tools over raw git in the shell. They use the workspace's" +
			"connected GitHub account; if it isn't connected, say so — never put a token in the shell.",
		Priority: 38,
	}}
}

func (m *Module) ctxWorkdir(ctx context.Context) (string, bool) {
	pp, ok := workdir.PathPolicyFromContext(ctx)
	if !ok || !pp.HasWorkdir() {
		return "", false
	}
	return pp.Root(), true
}

func (m *Module) status(ctx context.Context, _ json.RawMessage) (tool.Result, error) {
	wd, ok := m.ctxWorkdir(ctx)
	if !ok {
		return fail("no workspace directory in context"), nil
	}
	r := current()
	// Authoritative connection state, so the agent never has to guess: whether
	// GitHub is connected (account token), whether this workspace is bound to a
	// repo, and whether a git remote is actually set. Reported as a plain state
	// (not an error) even when the folder isn't a git repo yet.
	githubConnected := false
	if r.Token != nil {
		id, _ := tool.IdentityFromContext(ctx)
		if tok, terr := r.Token(ctx, id.UserID); terr == nil && tok != "" {
			githubConnected = true
		}
	}
	isRepo := gitrepo.HasGitRepo(wd)
	data := map[string]any{
		"is_git_repo":      isRepo,
		"github_connected": githubConnected,
		"remote_ready":     gitrepo.NativeOrigin(wd) != "",
	}
	if isRepo {
		if uncommitted, head, err := gitrepo.NativeStatus(wd); err == nil {
			data["uncommitted"] = uncommitted
			data["head"] = head
		}
		if branch, _ := gitrepo.NativeCurrentBranch(wd); branch != "" {
			data["branch"] = branch
		}
	}
	repoLinked := false
	if r.RepoLink != nil {
		if link, ok := r.RepoLink(wd); ok {
			repoLinked = true
			data["repo"] = link.FullName
			data["url"] = link.URL
			data["default_branch"] = link.Branch
		}
	}
	data["repo_linked"] = repoLinked
	return tool.Result{Success: true, Data: data}, nil
}

func (m *Module) createBranch(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(raw, &p)
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return fail("branch name is required"), nil
	}
	wd, ok := m.ctxWorkdir(ctx)
	if !ok {
		return fail("no workspace directory in context"), nil
	}
	if err := gitrepo.NativeCheckoutBranch(wd, name); err != nil {
		return fail(err.Error()), nil
	}
	return tool.Result{Success: true, Data: map[string]any{"branch": name}}, nil
}

func (m *Module) commitPush(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &p)
	msg := strings.TrimSpace(p.Message)
	if msg == "" {
		return fail("commit message is required"), nil
	}
	wd, ok := m.ctxWorkdir(ctx)
	if !ok {
		return fail("no workspace directory in context"), nil
	}
	r := current()
	if r.Token == nil {
		return fail("source control is not wired on this daemon"), nil
	}
	id, _ := tool.IdentityFromContext(ctx)
	token, err := r.Token(ctx, id.UserID)
	if err != nil || token == "" {
		return fail("your GitHub account is not connected — connect GitHub, then retry."), nil
	}
	// A workspace can be linked (github.json) yet have no git remote if it was
	// linked before its .git existed. Bind origin from the link so the push has
	// somewhere to go — no more "no remote configured" dead-ends.
	if gitrepo.HasGitRepo(wd) && gitrepo.NativeOrigin(wd) == "" && r.RepoLink != nil {
		if link, ok := r.RepoLink(wd); ok && link.FullName != "" {
			_ = gitrepo.NativeSetOrigin(wd, "https://github.com/"+link.FullName+".git")
		}
	}
	if gitrepo.NativeOrigin(wd) == "" {
		return fail("this workspace is not linked to a GitHub repository yet — call vcs.link_repo (create=true to make a new repo, or link an existing one), then retry."), nil
	}
	branch, _ := gitrepo.NativeCurrentBranch(wd)
	head, committed, err := gitrepo.NativeSync(ctx, wd, token, msg, "", "", branch)
	if err != nil {
		return fail(err.Error()), nil
	}
	return tool.Result{Success: true, Data: map[string]any{
		"branch": branch, "head": head, "committed": committed,
	}}, nil
}

func (m *Module) openPR(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		Title string `json:"title"`
		Body  string `json:"body"`
		Base  string `json:"base"`
	}
	_ = json.Unmarshal(raw, &p)
	title := strings.TrimSpace(p.Title)
	if title == "" {
		return fail("PR title is required"), nil
	}
	wd, ok := m.ctxWorkdir(ctx)
	if !ok {
		return fail("no workspace directory in context"), nil
	}
	r := current()
	if r.Token == nil || r.RepoLink == nil || r.OpenPR == nil {
		return fail("source control is not wired on this daemon"), nil
	}
	link, linked := r.RepoLink(wd)
	if !linked || link.FullName == "" {
		return fail("this workspace is not bound to a GitHub repository"), nil
	}
	head, _ := gitrepo.NativeCurrentBranch(wd)
	if head == "" {
		return fail("cannot open a PR from a detached HEAD — create a branch first"), nil
	}
	base := strings.TrimSpace(p.Base)
	if base == "" {
		base = link.Branch
	}
	if base == "" {
		base = "main"
	}
	if head == base {
		return fail(fmt.Sprintf("current branch %q is the base branch — create a feature branch first", head)), nil
	}
	id, _ := tool.IdentityFromContext(ctx)
	token, err := r.Token(ctx, id.UserID)
	if err != nil || token == "" {
		return fail("GitHub is not connected for this workspace — connect it first, then retry."), nil
	}
	url, number, err := r.OpenPR(ctx, token, link.FullName, head, base, title, p.Body)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "422") || strings.Contains(strings.ToLower(msg), "base") {
			return fail(fmt.Sprintf("cannot open a PR: the base branch %q does not exist on the remote yet — this is a fresh, empty repo. Publish it first by switching to it (vcs.create_branch %q) and vcs.commit_push. Do NOT use raw git.", base, base)), nil
		}
		return fail(msg), nil
	}
	return tool.Result{
		Success:  true,
		Data:     map[string]any{"url": url, "number": number, "head": head, "base": base},
		Metadata: map[string]any{"url": url},
	}, nil
}

func (m *Module) linkRepo(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		Repo    string `json:"repo"`
		Create  bool   `json:"create"`
		Private bool   `json:"private"`
	}
	_ = json.Unmarshal(raw, &p)
	repo := strings.TrimSpace(p.Repo)
	if repo == "" {
		return fail("repo is required"), nil
	}
	wd, ok := m.ctxWorkdir(ctx)
	if !ok {
		return fail("no workspace directory in context"), nil
	}
	r := current()
	if r.LinkRepo == nil {
		return fail("source control is not wired on this daemon"), nil
	}
	id, _ := tool.IdentityFromContext(ctx)
	info, err := r.LinkRepo(ctx, wd, id.UserID, repo, p.Create, p.Private)
	if err != nil {
		return fail(err.Error()), nil
	}
	return tool.Result{Success: true, Data: map[string]any{
		"repo": info.FullName, "url": info.URL, "branch": info.Branch,
	}}, nil
}

var allowedGitSubcommands = map[string]bool{
	"status": true, "diff": true, "log": true, "show": true,
	"branch": true, "checkout": true, "switch": true, "restore": true,
	"add": true, "rm": true, "mv": true, "commit": true,
	"merge": true, "rebase": true, "cherry-pick": true, "reset": true,
	"stash": true, "tag": true, "rev-parse": true, "ls-files": true,
	"remote": true, "fetch": true, "pull": true, "push": true,
	"ls-remote": true, "blame": true, "shortlog": true, "describe": true, "clean": true,
}

func validateGitArgs(args []string) string {
	sub := ""
	for _, a := range args {
		t := strings.TrimSpace(a)
		if t == "" {
			continue
		}
		lower := strings.ToLower(t)
		if strings.Contains(lower, ".tide") || strings.Contains(lower, ".appdb") {
			return "refused: git must not touch .tide/ or .appdb/ internal daemon directories"
		}
		if strings.HasPrefix(lower, "ext::") || strings.HasPrefix(lower, "file://") || strings.Contains(lower, "://") && !strings.HasPrefix(lower, "https://") {
			return "refused: only https:// remote URLs are permitted"
		}
		if sub == "" {
			if strings.HasPrefix(t, "-") {
				return "refused: git global flags before the subcommand are not allowed"
			}
			if !allowedGitSubcommands[lower] {
				return "refused: unsupported git subcommand " + t
			}
			sub = lower
			continue
		}
		for _, blocked := range []string{
			"-c", "--config", "--config-env", "-C",
			"--git-dir", "--work-tree", "--exec-path",
			"--upload-pack", "--receive-pack", "-u",
			"--namespace", "--super-prefix", "--bare",
		} {
			if t == blocked || strings.HasPrefix(t, blocked+"=") || (len(blocked) == 2 && strings.HasPrefix(t, blocked)) {
				return "refused: disallowed git option " + blocked
			}
		}
	}
	if sub == "" {
		return "args must begin with a git subcommand"
	}
	return ""
}

func (m *Module) gitCmd(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		Args []string `json:"args"`
	}
	_ = json.Unmarshal(raw, &p)
	if len(p.Args) == 0 {
		return fail("args is required, e.g. [\"status\"] or [\"merge\",\"feature/x\"]"), nil
	}
	wd, ok := m.ctxWorkdir(ctx)
	if !ok {
		return fail("no workspace directory in context"), nil
	}
	if msg := validateGitArgs(p.Args); msg != "" {
		return fail(msg), nil
	}
	token := ""
	if r := current(); r.Token != nil {
		id, _ := tool.IdentityFromContext(ctx)
		token, _ = r.Token(ctx, id.UserID)
	}
	out, err := gitrepo.RunGit(ctx, wd, token, p.Args)
	if err != nil {
		if out != "" {
			return fail(out), nil
		}
		return fail(err.Error()), nil
	}
	if out == "" {
		out = "(ok)"
	}
	return tool.Result{Success: true, Data: map[string]any{"output": out}}, nil
}

func fail(msg string) tool.Result { return tool.Result{Success: false, Error: msg} }
