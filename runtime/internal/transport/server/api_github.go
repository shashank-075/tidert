package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tidert/tidert/runtime/internal/infrastructure/gitrepo"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
)

const githubProviderKey = "github"

var githubAPIBase = "https://api.github.com"

const githubWorkspaceAppID = "@github-workspace"

const githubModeNative = "native"

type githubLinkState struct {
	FullName    string `json:"full_name"`
	URL         string `json:"url"`
	Branch      string `json:"branch"`
	Mode        string `json:"mode,omitempty"`
	LinkedAt    string `json:"linked_at"`
	LastPush    string `json:"last_push,omitempty"`
	LastPushSHA string `json:"last_push_sha,omitempty"`
}

func githubLinkPath(workdir string) string {
	return filepath.Join(workdir, ".tide", "github.json")
}

func readGithubLink(workdir string) *githubLinkState {
	b, err := os.ReadFile(githubLinkPath(workdir))
	if err != nil {
		return nil
	}
	var st githubLinkState
	if json.Unmarshal(b, &st) != nil || st.FullName == "" {
		return nil
	}
	return &st
}

func writeGithubLink(workdir string, st *githubLinkState) error {
	b, _ := json.MarshalIndent(st, "", "  ")
	if err := os.MkdirAll(filepath.Dir(githubLinkPath(workdir)), 0o755); err != nil {
		return err
	}
	return os.WriteFile(githubLinkPath(workdir), b, 0o600)
}

func githubFullNameFromURL(u string) string {
	u = strings.TrimSuffix(strings.TrimSpace(u), ".git")
	i := strings.Index(u, "github.com")
	if i < 0 {
		return ""
	}
	rest := strings.TrimLeft(u[i+len("github.com"):], ":/")
	parts := strings.Split(rest, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

func (d *Daemon) githubBindAndPush(w http.ResponseWriter, r *http.Request, wd, token, full string) {
	name, email := "", ""
	if login, lerr := githubLogin(token); lerr == nil {
		name, email = login, login+"@users.noreply.github.com"
	}
	// Push the branch the local history is actually on — a workspace that was
	// committed before connecting may be on "master" or a feature branch, not
	// "main". Only fall back to "main" for a fresh repo with no branch yet.
	branch, _ := gitrepo.NativeCurrentBranch(wd)
	if branch == "" {
		branch = "main"
	}
	ctx, cancel := longGitOp(w, r, 30*time.Minute)
	defer cancel()
	head, _, serr := gitrepo.NativeSync(ctx, wd, token, "tide: initial commit", name, email, branch)
	if serr != nil {
		writeError(w, http.StatusBadGateway, "git_push_failed", serr.Error())
		return
	}
	st := &githubLinkState{
		FullName:    full,
		URL:         "https://github.com/" + full,
		Branch:      branch,
		Mode:        githubModeNative,
		LinkedAt:    time.Now().UTC().Format(time.RFC3339),
		LastPush:    time.Now().UTC().Format(time.RFC3339),
		LastPushSHA: head,
	}
	if werr := writeGithubLink(wd, st); werr != nil {
		writeError(w, http.StatusInternalServerError, "link_persist_failed", werr.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"repo": st.FullName, "url": st.URL, "branch": st.Branch, "head": head, "mode": githubModeNative,
	})
}

// githubToken returns the caller's stored GitHub token. When it fails, callers
// reply 409 (not 401): "GitHub not linked" is app state, not a TideRT auth
// failure — a 401 makes the web transport treat the session as expired and pop
// the sign-in dialog, which looped the connect button into the TideRT login.
func (d *Daemon) githubToken(r *http.Request) (string, error) {
	if tok := d.githubTokenFor(r.Context(), userIDOf(r.Context())); tok != "" {
		return tok, nil
	}
	return "", errors.New("github not connected")
}

// githubTokenFor resolves a user's GitHub access token, used by BOTH the github/*
// HTTP endpoints and the coding agent's vcs module (clone/commit/push/open_pr) so
// they share one source. New system first: the Connector Hub (fresh token,
// refresh-on-read); the mcpoauth vault is a fallback for pre-cutover grants. Returns "" when not connected.
func (d *Daemon) githubTokenFor(ctx context.Context, userID string) string {
	if userID != "" && userID != "anonymous" {
		q := url.Values{}
		q.Set("provider", "github")
		q.Set("user_id", userID)
		if st, data, herr := hubProxy(ctx, http.MethodGet, "/token?"+q.Encode(), nil); herr == nil && st >= 200 && st < 300 {
			var resp struct {
				AccessToken string `json:"access_token"`
			}
			if json.Unmarshal(data, &resp) == nil && resp.AccessToken != "" {
				return resp.AccessToken
			}
		}
	}
	if d.mcpOAuth != nil {
		if tok, err := d.mcpOAuth.GetToken(ctx, userID, githubProviderKey); err == nil && tok != nil && tok.AccessToken != "" {
			return tok.AccessToken
		}
	}
	return ""
}

func (d *Daemon) githubOAuthCredsCtx(ctx context.Context) (clientID, clientSecret string) {
	return os.Getenv("TIDE_GITHUB_CLIENT_ID"), os.Getenv("TIDE_GITHUB_CLIENT_SECRET")
}

// githubRefreshToken renews a GitHub token from its refresh token (GitHub App
// user tokens expire ~8h and rotate; classic OAuth tokens don't expire and never
// reach here). Wired into mcpoauth's refresh-on-read registry.
func githubRefreshToken(ctx context.Context, clientID, clientSecret, refreshToken string) (*mcpoauth.Token, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	form.Set("client_id", clientID)
	form.Set("client_secret", clientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://github.com/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("github refresh: %d %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	if out.Error != "" || out.AccessToken == "" {
		return nil, fmt.Errorf("github refresh failed: %s", strings.TrimSpace(out.Error))
	}
	tok := &mcpoauth.Token{AccessToken: out.AccessToken, RefreshToken: out.RefreshToken, TokenType: "Bearer"}
	if out.ExpiresIn > 0 {
		tok.ExpiresAt = time.Now().UTC().Unix() + out.ExpiresIn
	}
	return tok, nil
}

func (d *Daemon) githubOAuthStart(w http.ResponseWriter, r *http.Request) {
	uid := userIDOf(r.Context())
	if uid == "" || uid == "anonymous" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "sign in required")
		return
	}
	// New system: connect GitHub through the Connector Hub (correct redirect URI —
	// <connector hub>/oauth/callback). The token lands in the Hub, where
	// githubToken() reads it for clone/push. Retires the legacy mcpoauth flow whose
	// redirect pointed at the account service.
	q := url.Values{}
	q.Set("provider", "github")
	q.Set("user_id", uid)
	st, data, err := hubProxy(r.Context(), http.MethodGet, "/connect?"+q.Encode(), nil)
	if err != nil {
		writeError(w, http.StatusBadGateway, "hub_unavailable", err.Error())
		return
	}
	if st < 200 || st >= 300 {
		passthrough(w, st, data)
		return
	}
	var resp struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	if json.Unmarshal(data, &resp) != nil || resp.AuthorizeURL == "" {
		writeError(w, http.StatusBadGateway, "github_oauth_failed", "hub returned no authorize url")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"auth_url": resp.AuthorizeURL, "state": ""})
}

type githubRepoView struct {
	FullName      string `json:"full_name"`
	Name          string `json:"name"`
	Private       bool   `json:"private"`
	Description   string `json:"description"`
	DefaultBranch string `json:"default_branch"`
	PushedAt      string `json:"pushed_at"`
	URL           string `json:"url"`
}

func (d *Daemon) githubRepos(w http.ResponseWriter, r *http.Request) {
	token, err := d.githubToken(r)
	if err != nil {
		writeError(w, http.StatusConflict, "github_not_connected", err.Error())
		return
	}
	b, code, err := githubAPI(token, "GET",
		"/user/repos?per_page=100&sort=pushed&affiliation=owner,collaborator,organization_member", nil)
	if err == nil && (code == http.StatusUnauthorized || code == http.StatusForbidden) {
		writeError(w, http.StatusConflict, "github_not_connected", "GitHub no longer accepts this connection; reconnect GitHub")
		return
	}
	if err != nil || code != 200 {
		writeError(w, http.StatusBadGateway, "github_repos_failed",
			fmt.Sprintf("github /user/repos: %d %v", code, err))
		return
	}
	var raw []struct {
		FullName      string `json:"full_name"`
		Name          string `json:"name"`
		Private       bool   `json:"private"`
		Description   string `json:"description"`
		DefaultBranch string `json:"default_branch"`
		PushedAt      string `json:"pushed_at"`
		HTMLURL       string `json:"html_url"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		writeError(w, http.StatusBadGateway, "github_repos_parse", err.Error())
		return
	}
	repos := make([]githubRepoView, 0, len(raw))
	for _, x := range raw {
		repos = append(repos, githubRepoView{
			FullName: x.FullName, Name: x.Name, Private: x.Private,
			Description: x.Description, DefaultBranch: x.DefaultBranch,
			PushedAt: x.PushedAt, URL: x.HTMLURL,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": repos, "count": len(repos)})
}

func longGitOp(w http.ResponseWriter, r *http.Request, timeout time.Duration) (context.Context, context.CancelFunc) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	return context.WithTimeout(context.WithoutCancel(r.Context()), timeout)
}

func (d *Daemon) githubClone(w http.ResponseWriter, r *http.Request) {
	sid := chi.URLParam(r, "session_id")
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeError(w, http.StatusBadRequest, "no_workdir", "session has no workdir")
		return
	}
	token, err := d.githubToken(r)
	if err != nil {
		writeError(w, http.StatusConflict, "github_not_connected", err.Error())
		return
	}
	var req struct {
		Repo    string `json:"repo"`
		Branch  string `json:"branch"`
		Replace bool   `json:"replace"`
	}
	if err := readJSONLenient(r, &req); err != nil || strings.TrimSpace(req.Repo) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "repo is required")
		return
	}
	full := strings.TrimSpace(req.Repo)
	if !strings.Contains(full, "/") {
		login, lerr := githubLogin(token)
		if lerr != nil {
			writeError(w, http.StatusBadGateway, "github_user_failed", lerr.Error())
			return
		}
		full = login + "/" + full
	}
	ctx, cancel := longGitOp(w, r, 30*time.Minute)
	defer cancel()
	branch, head, err := gitrepo.CloneRepo(ctx, wd, "https://github.com/"+full+".git", strings.TrimSpace(req.Branch), token, req.Replace)
	if err != nil {
		if errors.Is(err, gitrepo.ErrWorkdirNotEmpty) {
			writeError(w, http.StatusConflict, "workspace_not_empty", err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, "github_clone_failed", err.Error())
		return
	}
	st := &githubLinkState{
		FullName:    full,
		URL:         "https://github.com/" + full,
		Branch:      branch,
		Mode:        githubModeNative,
		LinkedAt:    time.Now().UTC().Format(time.RFC3339),
		LastPushSHA: head,
	}
	if err := writeGithubLink(wd, st); err != nil {
		writeError(w, http.StatusInternalServerError, "link_persist_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"repo": st.FullName, "url": st.URL, "branch": st.Branch,
		"head": head, "mode": githubModeNative,
	})
}

func (d *Daemon) githubCreate(w http.ResponseWriter, r *http.Request) {
	sid := chi.URLParam(r, "session_id")
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeError(w, http.StatusBadRequest, "no_workdir", "session has no workdir")
		return
	}
	token, err := d.githubToken(r)
	if err != nil {
		writeError(w, http.StatusConflict, "github_not_connected", err.Error())
		return
	}
	if cur := readGithubLink(wd); cur != nil && cur.Mode == githubModeNative {
		writeError(w, http.StatusConflict, "github_cloned_workspace", "this workspace is already bound to a repository")
		return
	}
	if origin := gitrepo.NativeOrigin(wd); origin != "" {
		if full := githubFullNameFromURL(origin); full != "" {
			d.githubBindAndPush(w, r, wd, token, full)
			return
		}
	}
	var req struct {
		Repo    string `json:"repo"`
		Private bool   `json:"private"`
	}
	if err := readJSONLenient(r, &req); err != nil || strings.TrimSpace(req.Repo) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "repo is required")
		return
	}
	full, err := githubCreateRepo(r.Context().Done(), token, strings.TrimSpace(req.Repo), req.Private)
	if err != nil {
		writeError(w, http.StatusBadGateway, "github_create_failed", err.Error())
		return
	}
	repoURL := "https://github.com/" + full + ".git"
	// A workspace with local commits already has a .git but no origin (the user
	// committed first, then connected GitHub). InitRepo refuses an existing repo,
	// so attach origin to it instead of erroring — that's what lets those commits
	// push. A fresh workspace (no .git) still gets a clean init.
	if gitrepo.HasGitRepo(wd) {
		if err := gitrepo.NativeSetOrigin(wd, repoURL); err != nil {
			writeError(w, http.StatusInternalServerError, "git_remote_failed", err.Error())
			return
		}
	} else if err := gitrepo.InitRepo(wd, repoURL, "main"); err != nil {
		if errors.Is(err, gitrepo.ErrWorkdirNotEmpty) {
			writeError(w, http.StatusConflict, "workspace_not_empty", err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "git_init_failed", err.Error())
		return
	}
	d.githubBindAndPush(w, r, wd, token, full)
}

func (d *Daemon) githubPull(w http.ResponseWriter, r *http.Request) {
	sid := chi.URLParam(r, "session_id")
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	token, err := d.githubToken(r)
	if err != nil {
		writeError(w, http.StatusConflict, "github_not_connected", err.Error())
		return
	}
	st := readGithubLink(wd)
	if st == nil || st.Mode != githubModeNative {
		writeError(w, http.StatusConflict, "github_not_cloned", "this workspace is not a cloned repository")
		return
	}
	ctx, cancel := longGitOp(w, r, 30*time.Minute)
	defer cancel()
	head, updated, err := gitrepo.NativePull(ctx, wd, token)
	if err != nil {
		writeError(w, http.StatusConflict, "git_pull_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"repo": st.FullName, "branch": st.Branch, "head": head, "updated": updated,
	})
}

func (d *Daemon) githubStatus(w http.ResponseWriter, r *http.Request) {
	sid := chi.URLParam(r, "session_id")
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	connected := false
	if _, terr := d.githubToken(r); terr == nil {
		connected = true
	}
	out := map[string]any{"connected": connected, "empty": !gitrepo.WorkdirHasContent(wd)}
	if st := readGithubLink(wd); st != nil {
		out["repo"] = st.FullName
		out["url"] = st.URL
		out["branch"] = st.Branch
		out["last_push"] = st.LastPush
		if st.Mode != "" {
			out["mode"] = st.Mode
		}
		if st.Mode == githubModeNative {
			if unc, head, nerr := gitrepo.NativeStatus(wd); nerr == nil {
				out["uncommitted"] = unc
				out["head"] = head
			}
		} else if repo, oerr := gitrepo.Open(wd); oerr == nil {
			if changes, cerr := repo.Changes(); cerr == nil {
				out["uncommitted"] = len(changes)
			}
			if log, lerr := repo.Log(); lerr == nil {
				ahead := 0
				for _, c := range log {
					if c.Sha == st.LastPushSHA {
						break
					}
					ahead++
				}
				out["ahead"] = ahead
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// linkRepoToWorkspace binds a workspace to a GitHub repo (creating it when
// create=true), then GUARANTEES a local repo + an "origin" remote so a later
// vcs.commit_push always has somewhere to push. Previously origin was only set
// when a .git already existed at link time, so a fresh workspace could be
// "linked" yet unpushable. Shared by the HTTP link endpoint and the vcs
// module's link_repo tool so both behave identically.
func (d *Daemon) linkRepoToWorkspace(ctx context.Context, wd, userID, repo string, create, private bool) (*githubLinkState, error) {
	if d.githubTokenFor(ctx, userID) == "" {
		return nil, errors.New("github not connected")
	}
	full := strings.TrimSpace(repo)
	if full == "" {
		return nil, errors.New("repo is required")
	}
	token := d.githubTokenFor(ctx, userID)
	var err error
	if create {
		full, err = githubCreateRepo(ctx.Done(), token, full, private)
		if err != nil {
			return nil, err
		}
	} else if !strings.Contains(full, "/") {
		login, lerr := githubLogin(token)
		if lerr != nil {
			return nil, lerr
		}
		full = login + "/" + full
	}
	remoteURL := "https://github.com/" + full + ".git"
	branch := "main"
	if gitrepo.HasGitRepo(wd) {
		if err := gitrepo.NativeSetOrigin(wd, remoteURL); err != nil {
			return nil, err
		}
		if cur, _ := gitrepo.NativeCurrentBranch(wd); cur != "" {
			branch = cur
		}
	} else if err := gitrepo.InitRepo(wd, remoteURL, branch); err != nil {
		return nil, err
	}
	st := &githubLinkState{
		FullName: full,
		URL:      "https://github.com/" + full,
		Branch:   branch,
		LinkedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if err := writeGithubLink(wd, st); err != nil {
		return nil, err
	}
	return st, nil
}

func (d *Daemon) githubLink(w http.ResponseWriter, r *http.Request) {
	sid := chi.URLParam(r, "session_id")
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if _, terr := d.githubToken(r); terr != nil {
		writeError(w, http.StatusConflict, "github_not_connected", terr.Error())
		return
	}
	if cur := readGithubLink(wd); cur != nil && cur.Mode == githubModeNative {
		writeError(w, http.StatusConflict, "github_cloned_workspace",
			"this workspace is a cloned repository; it cannot be re-linked")
		return
	}
	var req struct {
		Repo    string `json:"repo"`
		Create  bool   `json:"create"`
		Private bool   `json:"private"`
	}
	if err := readJSONLenient(r, &req); err != nil || strings.TrimSpace(req.Repo) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "repo is required")
		return
	}
	st, err := d.linkRepoToWorkspace(r.Context(), wd, userIDOf(r.Context()), req.Repo, req.Create, req.Private)
	if err != nil {
		writeError(w, http.StatusBadGateway, "github_link_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repo": st.FullName, "url": st.URL, "branch": st.Branch})
}

func (d *Daemon) githubPush(w http.ResponseWriter, r *http.Request) {
	sid := chi.URLParam(r, "session_id")
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	token, err := d.githubToken(r)
	if err != nil {
		writeError(w, http.StatusConflict, "github_not_connected", err.Error())
		return
	}
	st := readGithubLink(wd)
	if st == nil {
		writeError(w, http.StatusConflict, "github_not_linked", "link a repository first")
		return
	}
	if st.Mode == githubModeNative {
		var req struct {
			Message string `json:"message"`
		}
		_ = readJSONLenient(r, &req)
		msg := strings.TrimSpace(req.Message)
		if msg == "" {
			msg = "tide: workspace sync"
		}
		name, email := "", ""
		if login, lerr := githubLogin(token); lerr == nil {
			name, email = login, login+"@users.noreply.github.com"
		}
		ctx, cancel := longGitOp(w, r, 30*time.Minute)
		defer cancel()
		head, committed, serr := gitrepo.NativeSync(ctx, wd, token, msg, name, email, st.Branch)
		if serr != nil {
			writeError(w, http.StatusBadGateway, "git_push_failed", serr.Error())
			return
		}
		st.LastPush = time.Now().UTC().Format(time.RFC3339)
		st.LastPushSHA = head
		_ = writeGithubLink(wd, st)
		writeJSON(w, http.StatusOK, map[string]any{
			"repo": st.FullName, "url": st.URL, "branch": st.Branch,
			"commit": head, "committed": committed, "mode": githubModeNative,
		})
		return
	}
	repo, err := gitrepo.Open(wd)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "git_open_failed", err.Error())
		return
	}
	head, err := repo.HeadSHA()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "git_head_failed", err.Error())
		return
	}
	if head == "" {
		writeError(w, http.StatusConflict, "github_nothing_to_push",
			"commit your changes in the workspace first, then push")
		return
	}
	uncommitted := 0
	if changes, cerr := repo.Changes(); cerr == nil {
		uncommitted = len(changes)
	}
	remote := "https://github.com/" + st.FullName + ".git"
	if err := repo.PushToRemote(remote, token, st.Branch); err != nil {
		writeError(w, http.StatusBadGateway, "git_push_failed", err.Error())
		return
	}
	st.LastPush = time.Now().UTC().Format(time.RFC3339)
	st.LastPushSHA = head
	_ = writeGithubLink(wd, st)
	writeJSON(w, http.StatusOK, map[string]any{
		"repo": st.FullName, "url": st.URL, "branch": st.Branch,
		"commit": head, "uncommitted": uncommitted,
	})
}

func githubAPI(token, method, path string, body any) ([]byte, int, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, githubAPIBase+path, rd)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	cl := &http.Client{Timeout: 20 * time.Second}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return b, resp.StatusCode, nil
}

// githubOpenPR opens a pull request via the GitHub API, reusing the connected
// account's token. Additive: it introduces no new route and alters no existing
// handler — the vcs agent module calls it through an injected resolver.
func (d *Daemon) githubOpenPR(_ context.Context, token, fullName, head, base, title, body string) (string, int, error) {
	b, code, err := githubAPI(token, "POST", "/repos/"+fullName+"/pulls", map[string]any{
		"title": title, "head": head, "base": base, "body": body,
	})
	if err != nil {
		return "", 0, err
	}
	if code < 200 || code >= 300 {
		return "", 0, fmt.Errorf("github create PR (%d): %s", code, string(b))
	}
	var pr struct {
		HTMLURL string `json:"html_url"`
		Number  int    `json:"number"`
	}
	if err := json.Unmarshal(b, &pr); err != nil {
		return "", 0, err
	}
	return pr.HTMLURL, pr.Number, nil
}

func githubLogin(token string) (string, error) {
	b, code, err := githubAPI(token, "GET", "/user", nil)
	if err != nil || code != 200 {
		return "", fmt.Errorf("github /user: %d %v", code, err)
	}
	var u struct {
		Login string `json:"login"`
	}
	if json.Unmarshal(b, &u) != nil || u.Login == "" {
		return "", errors.New("github /user: bad response")
	}
	return u.Login, nil
}

func githubCreateRepo(_ <-chan struct{}, token, name string, private bool) (string, error) {
	short := name
	if i := strings.LastIndexByte(short, '/'); i >= 0 {
		short = short[i+1:]
	}
	b, code, err := githubAPI(token, "POST", "/user/repos", map[string]any{
		"name": short, "private": private, "auto_init": false,
	})
	if err != nil {
		return "", err
	}
	if code != 201 && code != 200 {
		return "", fmt.Errorf("github create repo: %d %s", code, strings.TrimSpace(string(b)))
	}
	var out struct {
		FullName string `json:"full_name"`
	}
	if json.Unmarshal(b, &out) != nil || out.FullName == "" {
		return "", errors.New("github create repo: bad response")
	}
	return out.FullName, nil
}
