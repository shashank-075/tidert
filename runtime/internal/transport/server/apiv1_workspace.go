package server

import (
	"bufio"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	gogit "github.com/go-git/go-git/v5"
	"github.com/tidert/tidert/runtime/internal/application/workdir"
)

const v1WorkspaceDirsMax = 250

type v1GitInfo struct {
	IsRepo   bool   `json:"is_repo"`
	Branch   string `json:"branch,omitempty"`
	Head     string `json:"head,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	Root     string `json:"root,omitempty"`
}

type v1DirectoryEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	IsGitRepo bool   `json:"is_git_repo"`
	IsProject bool   `json:"is_project"`
}

// v1InspectGitRepo resolves the enclosing Git repository and current branch/HEAD
// directly from .git metadata (including git worktrees where .git is a gitdir pointer)
// without spawning subprocesses.
func v1InspectGitRepo(dir string) *v1GitInfo {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil
	}
	cur := filepath.Clean(dir)
	for {
		dotGit := filepath.Join(cur, ".git")
		fi, err := os.Stat(dotGit)
		if err == nil {
			gitDir := dotGit
			if !fi.IsDir() {
				raw, rerr := os.ReadFile(dotGit)
				if rerr != nil || len(raw) > 1024 {
					return nil
				}
				line := strings.TrimSpace(string(raw))
				target, ok := strings.CutPrefix(line, "gitdir:")
				if !ok {
					return nil
				}
				target = strings.TrimSpace(target)
				if target == "" {
					return nil
				}
				if !filepath.IsAbs(target) {
					target = filepath.Join(cur, target)
				}
				gitDir = filepath.Clean(target)
				if !v1LooksLikeGitDir(gitDir) {
					return nil
				}
			}
			headRaw, herr := os.ReadFile(filepath.Join(gitDir, "HEAD"))
			if herr != nil || len(headRaw) > 1024 {
				return nil
			}
			headLine := strings.TrimSpace(string(headRaw))
			info := &v1GitInfo{
				IsRepo: true,
				Root:   cur,
			}
			if ref, isRef := strings.CutPrefix(headLine, "ref:"); isRef {
				ref = strings.TrimSpace(ref)
				if branch, ok := strings.CutPrefix(ref, "refs/heads/"); ok && branch != "" {
					info.Branch = branch
				} else if ref != "" {
					info.Branch = filepath.Base(ref)
				}
				if sha := v1ResolveGitRefSHA(gitDir, ref); len(sha) >= 7 {
					info.Head = sha[:7]
				}
			} else if len(headLine) >= 7 {
				info.Detached = true
				info.Branch = "HEAD"
				if len(headLine) > 7 {
					info.Head = headLine[:7]
				} else {
					info.Head = headLine
				}
			}
			return info
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return nil
		}
		cur = parent
	}
}

func v1LooksLikeGitDir(dir string) bool {
	sep := string(filepath.Separator)
	return filepath.Base(dir) == ".git" || strings.HasSuffix(dir, ".git") || strings.Contains(dir+sep, sep+".git"+sep)
}

func v1ResolveGitRefSHA(gitDir, ref string) string {
	if !strings.HasPrefix(ref, "refs/") || strings.Contains(ref, "..") {
		return ""
	}
	commonDir := gitDir
	if rawCommon, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil && len(rawCommon) <= 512 {
		rel := strings.TrimSpace(string(rawCommon))
		if rel != "" {
			if filepath.IsAbs(rel) {
				commonDir = filepath.Clean(rel)
			} else {
				commonDir = filepath.Clean(filepath.Join(gitDir, rel))
			}
			if !v1LooksLikeGitDir(commonDir) {
				commonDir = gitDir
			}
		}
	}
	for _, base := range []string{gitDir, commonDir} {
		if raw, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(ref))); err == nil && len(raw) <= 256 {
			if sha := strings.TrimSpace(string(raw)); len(sha) >= 7 {
				return sha
			}
		}
	}
	f, err := os.Open(filepath.Join(commonDir, "packed-refs"))
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "^") {
			continue
		}
		sha, name, ok := strings.Cut(line, " ")
		if ok && strings.TrimSpace(name) == ref && len(sha) >= 7 {
			return sha
		}
	}
	return ""
}

func v1WalkWorkspaceFiles(wd, query string) ([]v1File, bool) {
	files := []v1File{}
	truncated := false
	if wd == "" {
		return files, false
	}
	_ = filepath.WalkDir(wd, func(abs string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(wd, abs)
		if rerr != nil || rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if e.IsDir() {
			if strings.HasPrefix(e.Name(), ".") || v1SkippedDirs[e.Name()] || strings.Count(rel, "/") >= v1FileDepthMax {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(e.Name(), ".") || isShadowRel(rel) || !e.Type().IsRegular() {
			return nil
		}
		if query != "" && !strings.Contains(strings.ToLower(rel), query) {
			return nil
		}
		if len(files) >= v1FilesMax {
			truncated = true
			return filepath.SkipAll
		}
		info, ierr := e.Info()
		if ierr != nil {
			return nil
		}
		files = append(files, v1File{
			Path:       rel,
			Size:       info.Size(),
			Type:       v1FileType(rel),
			ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
		})
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].ModifiedAt > files[j].ModifiedAt })
	return files, truncated
}

func (d *Daemon) v1ResolveAllowedWorkdir(w http.ResponseWriter, r *http.Request, raw string) (string, bool) {
	p := v1PrincipalOf(r.Context())
	if !d.v1PrincipalAllowsWorkdir(r.Context(), p) {
		v1Fail(w, r, v1Problem{
			Status:  http.StatusForbidden,
			Code:    "workdir_forbidden",
			Message: "working directories are managed by the server for project users",
		})
		return "", false
	}

	home, _ := os.UserHomeDir()
	candidate := strings.TrimSpace(raw)
	switch {
	case candidate == "" || candidate == "~":
		if home != "" {
			candidate = home
		} else if cwd, err := os.Getwd(); err == nil {
			candidate = cwd
		}
	case strings.HasPrefix(candidate, "~/") && home != "":
		candidate = filepath.Join(home, filepath.FromSlash(candidate[2:]))
	}

	if !filepath.IsAbs(candidate) {
		v1Invalid(w, r, "workdir", "an absolute directory path is required")
		return "", false
	}

	cleaned := filepath.Clean(candidate)
	if v1HiddenPath(cleaned) {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "workdir_forbidden", Message: "a hidden directory cannot be a working directory"})
		return "", false
	}
	info, err := os.Stat(cleaned)
	if err != nil {
		if os.IsNotExist(err) {
			v1Fail(w, r, v1Problem{
				Status:  http.StatusNotFound,
				Code:    "workdir_not_found",
				Message: "no directory at this path",
			})
			return "", false
		}
		v1Invalid(w, r, "workdir", "directory cannot be accessed")
		return "", false
	}
	if !info.IsDir() {
		v1Invalid(w, r, "workdir", "path is not a directory")
		return "", false
	}

	resolved := cleaned
	if realPath, rerr := filepath.EvalSymlinks(cleaned); rerr == nil && realPath != "" {
		resolved = realPath
	}
	if v1HiddenPath(resolved) {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "workdir_forbidden", Message: "a hidden directory cannot be a working directory"})
		return "", false
	}
	return resolved, true
}

// v1HiddenPath reports whether an absolute path goes through a hidden
// directory, such as ~/.ssh or ~/.config, which the file routes never open.
func v1HiddenPath(abs string) bool {
	for _, part := range strings.Split(filepath.ToSlash(abs), "/") {
		if strings.HasPrefix(part, ".") && part != "." && part != ".." {
			return true
		}
	}
	return false
}

func (d *Daemon) v1WorkspaceInspect(w http.ResponseWriter, r *http.Request) {
	wd, ok := d.v1ResolveAllowedWorkdir(w, r, r.URL.Query().Get("workdir"))
	if !ok {
		return
	}
	home, _ := os.UserHomeDir()
	parent := filepath.Dir(wd)
	if parent == wd {
		parent = ""
	}
	entries, _ := os.ReadDir(wd)
	dirs := make([]v1DirectoryEntry, 0, min(len(entries), v1WorkspaceDirsMax))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || v1SkippedDirs[name] {
			continue
		}
		isDir := entry.IsDir()
		if !isDir && entry.Type()&os.ModeSymlink != 0 {
			if fi, err := os.Stat(filepath.Join(wd, name)); err == nil && fi.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			continue
		}
		childAbs := filepath.Join(wd, name)
		_, gitErr := os.Stat(filepath.Join(childAbs, ".git"))
		dirs = append(dirs, v1DirectoryEntry{
			Name:      name,
			Path:      childAbs,
			IsGitRepo: gitErr == nil,
			IsProject: isCodeProject(childAbs),
		})
		if len(dirs) >= v1WorkspaceDirsMax {
			break
		}
	}
	sort.Slice(dirs, func(i, j int) bool {
		return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name)
	})

	out := map[string]any{
		"workdir":     wd,
		"name":        filepath.Base(wd),
		"parent":      parent,
		"home":        home,
		"is_project":  isCodeProject(wd),
		"directories": dirs,
	}
	if gitInfo := v1InspectGitRepo(wd); gitInfo != nil {
		out["git"] = gitInfo
	}
	v1OK(w, http.StatusOK, out)
}

func (d *Daemon) v1WorkspaceGitInit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Workdir string `json:"workdir"`
	}
	if !v1Decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Workdir) == "" {
		v1Invalid(w, r, "workdir", "an absolute directory path is required")
		return
	}
	wd, ok := d.v1ResolveAllowedWorkdir(w, r, req.Workdir)
	if !ok {
		return
	}
	if existing := v1InspectGitRepo(wd); existing != nil && existing.IsRepo {
		v1OK(w, http.StatusOK, map[string]any{
			"workdir":     wd,
			"initialized": false,
			"git":         existing,
		})
		return
	}

	cmd := exec.CommandContext(r.Context(), "git", "-C", wd, "init")
	if err := cmd.Run(); err != nil {
		if _, gerr := gogit.PlainInit(wd, false); gerr != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
			return
		}
	}

	_, _ = d.invokeWorkspace(r.Context(), "baseline", wd, nil)
	gitInfo := v1InspectGitRepo(wd)
	if gitInfo == nil {
		gitInfo = &v1GitInfo{IsRepo: true, Branch: "main", Root: wd}
	}
	v1OK(w, http.StatusCreated, map[string]any{
		"workdir":     wd,
		"initialized": true,
		"git":         gitInfo,
	})
}

func (d *Daemon) v1WorkspaceFiles(w http.ResponseWriter, r *http.Request) {
	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	if len(query) > 200 {
		v1Invalid(w, r, "q", "at most 200 characters")
		return
	}
	wd, ok := d.v1ResolveAllowedWorkdir(w, r, r.URL.Query().Get("workdir"))
	if !ok {
		return
	}
	files, truncated := v1WalkWorkspaceFiles(wd, query)
	out := map[string]any{
		"workdir":     wd,
		"data":        files,
		"files":       files,
		"truncated":   truncated,
		"next_cursor": nil,
	}
	if gitInfo := v1InspectGitRepo(wd); gitInfo != nil {
		out["git"] = gitInfo
	}
	v1OK(w, http.StatusOK, out)
}

func (d *Daemon) v1WorkspaceFileContent(w http.ResponseWriter, r *http.Request) {
	wd, ok := d.v1ResolveAllowedWorkdir(w, r, r.URL.Query().Get("workdir"))
	if !ok {
		return
	}
	notFound := v1Problem{
		Status:  http.StatusNotFound,
		Code:    "file_not_found",
		Message: "no file with this path in this workspace",
	}
	rawRel := r.URL.Query().Get("path")
	cleanRel, valid := v1ValidRelativeFilePath(rawRel)
	if !valid {
		v1Fail(w, r, notFound)
		return
	}
	abs, err := workdir.NewPolicy(workdir.Options{Root: wd}).Enforce(cleanRel)
	if err != nil {
		v1Fail(w, r, notFound)
		return
	}
	info, err := os.Stat(abs)
	if err != nil || !info.Mode().IsRegular() {
		v1Fail(w, r, notFound)
		return
	}
	if info.Size() > v1FileContentMax {
		v1Fail(w, r, v1Problem{
			Status:  http.StatusRequestEntityTooLarge,
			Code:    "file_too_large",
			Message: "this file is too large to read here",
		})
		return
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	if isBinaryContent(data) || !utf8.Valid(data) {
		v1Fail(w, r, v1Problem{
			Status:  http.StatusUnsupportedMediaType,
			Code:    "binary_file",
			Message: "this file is not text",
		})
		return
	}
	v1OK(w, http.StatusOK, map[string]any{
		"workdir": wd,
		"path":    cleanRel,
		"size":    info.Size(),
		"type":    v1FileType(abs),
		"content": string(data),
	})
}
