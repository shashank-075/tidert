package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/workdir"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/modules/filesystem"
)

func (d *Daemon) sessionWorkdir(ctx context.Context, sid string) (string, error) {
	lookupID := sid
	if root, _, isSub := sessionstore.SubAgentSession(sid); isSub {
		lookupID = root
	}
	state, err := d.requireOwnedSession(ctx, lookupID)
	if err != nil {
		return "", err
	}
	state.RLock()
	wd := state.Workdir
	state.RUnlock()
	return wd, nil
}

const workspaceCallTimeout = 120 * time.Second

func (d *Daemon) invokeWorkspace(ctx context.Context, action, workdir string, extra map[string]any) (any, error) {
	if d == nil || d.bus == nil {
		return nil, fmt.Errorf("workspace service unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, workspaceCallTimeout)
	defer cancel()
	params := map[string]any{"workdir": workdir}
	for k, v := range extra {
		params[k] = v
	}
	raw, _ := json.Marshal(params)
	res, err := d.bus.Call(ctx, "workspace", action, raw)
	if err != nil {
		return nil, err
	}
	if !res.Success {
		return nil, fmt.Errorf("%s", res.Error)
	}
	return res.Data, nil
}

func (d *Daemon) baselineWorkspaceAsync(workdir string) {
	if workdir == "" {
		return
	}
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				d.logger.Warn("workspace baseline panicked", "workdir", workdir, "panic", rec)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if _, err := d.invokeWorkspace(ctx, "baseline", workdir, nil); err != nil {
			d.logger.Warn("workspace baseline failed", "workdir", workdir, "err", err.Error())
		}
	}()
}

func (d *Daemon) getWorkspaceChanges(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeJSON(w, http.StatusOK, map[string]any{"files": []any{}})
		return
	}
	var extra map[string]any
	switch r.URL.Query().Get("include_diffs") {
	case "1", "true", "yes":
		extra = map[string]any{"include_diffs": true}
	}
	data, err := d.invokeWorkspace(r.Context(), "changes", wd, extra)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (d *Daemon) getWorkspaceDiff(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	path := r.URL.Query().Get("path")
	if path == "" {
		writeError(w, http.StatusBadRequest, "missing_path", "query param `path` is required")
		return
	}
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeError(w, http.StatusBadRequest, "no_workdir", "session has no workdir")
		return
	}
	if isShadowRel(path) {
		writeError(w, http.StatusForbidden, "forbidden_path", "path is daemon-internal")
		return
	}
	pp := workdir.NewPolicy(workdir.Options{Root: wd})
	abs, perr := pp.Enforce(path)
	if perr != nil || isShadowRel(pp.Rel(abs)) {
		writeError(w, http.StatusForbidden, "forbidden_path", "path is outside workspace or daemon-internal")
		return
	}
	data, err := d.invokeWorkspace(r.Context(), "diff", wd, map[string]any{"path": filepath.ToSlash(path)})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (d *Daemon) postWorkspaceCommit(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeError(w, http.StatusBadRequest, "no_workdir", "session has no workdir")
		return
	}
	var body struct {
		Message string   `json:"message"`
		Paths   []string `json:"paths"`
	}
	if r.ContentLength > 0 {
		if err := readJSONLenient(r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	data, err := d.invokeWorkspace(r.Context(), "commit", wd, map[string]any{"message": body.Message, "paths": body.Paths})
	if err != nil {
		if strings.Contains(err.Error(), "nothing approved") {
			writeError(w, http.StatusBadRequest, "nothing_to_commit", "approve at least one change before committing")
			return
		}
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}
	if d.workspaceLive != nil {
		d.workspaceLive.FileChanged(sid, wd)
	}
	writeJSON(w, http.StatusOK, data)
}

func (d *Daemon) workspaceFileAction(w http.ResponseWriter, r *http.Request, action string) {
	sid := sessionIDParam(r)
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeError(w, http.StatusBadRequest, "no_workdir", "session has no workdir")
		return
	}
	var body struct {
		Path    string   `json:"path"`
		Paths   []string `json:"paths"`
		Message string   `json:"message"`
	}
	if err := readJSONLenient(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	paths := append([]string{}, body.Paths...)
	if strings.TrimSpace(body.Path) != "" {
		paths = append(paths, body.Path)
	}
	if len(paths) == 0 {
		writeError(w, http.StatusBadRequest, "missing_path", "provide `path` or `paths`")
		return
	}
	pp := workdir.NewPolicy(workdir.Options{Root: wd})
	clean := make([]string, 0, len(paths))
	for _, p := range paths {
		if isShadowRel(p) {
			writeError(w, http.StatusForbidden, "forbidden_path", "path is daemon-internal")
			return
		}
		abs, perr := pp.Enforce(p)
		if perr != nil || isShadowRel(pp.Rel(abs)) {
			writeError(w, http.StatusForbidden, "forbidden_path", "path is outside workspace or daemon-internal")
			return
		}
		clean = append(clean, filepath.ToSlash(p))
	}
	data, err := d.invokeWorkspace(r.Context(), action, wd, map[string]any{"paths": clean, "message": body.Message})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}
	if d.workspaceLive != nil {
		d.workspaceLive.FileChanged(sid, wd)
	}
	writeJSON(w, http.StatusOK, data)
}

func (d *Daemon) postWorkspaceApprove(w http.ResponseWriter, r *http.Request) {
	d.workspaceFileAction(w, r, "approve")
}

func (d *Daemon) postWorkspaceReject(w http.ResponseWriter, r *http.Request) {
	d.workspaceFileAction(w, r, "reject")
}

func (d *Daemon) postWorkspaceApproveHunks(w http.ResponseWriter, r *http.Request) {
	d.workspaceHunkAction(w, r, "approve_hunks")
}

func (d *Daemon) postWorkspaceRejectHunks(w http.ResponseWriter, r *http.Request) {
	d.workspaceHunkAction(w, r, "reject_hunks")
}

func (d *Daemon) workspaceHunkAction(w http.ResponseWriter, r *http.Request, action string) {
	sid := sessionIDParam(r)
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeError(w, http.StatusBadRequest, "no_workdir", "session has no workdir")
		return
	}
	var body struct {
		Path    string   `json:"path"`
		Hunks   []string `json:"hunks"`
		Message string   `json:"message"`
	}
	if err := readJSONLenient(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if strings.TrimSpace(body.Path) == "" {
		writeError(w, http.StatusBadRequest, "missing_path", "provide `path`")
		return
	}
	if len(body.Hunks) == 0 {
		writeError(w, http.StatusBadRequest, "missing_hunks", "provide `hunks`")
		return
	}
	if isShadowRel(body.Path) {
		writeError(w, http.StatusForbidden, "forbidden_path", "path is daemon-internal")
		return
	}
	pp := workdir.NewPolicy(workdir.Options{Root: wd})
	absHunk, perr := pp.Enforce(body.Path)
	if perr != nil || isShadowRel(pp.Rel(absHunk)) {
		writeError(w, http.StatusForbidden, "forbidden_path", "path is outside workspace or daemon-internal")
		return
	}
	data, err := d.invokeWorkspace(r.Context(), action, wd, map[string]any{
		"path":    filepath.ToSlash(body.Path),
		"hunks":   body.Hunks,
		"message": body.Message,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}
	if d.workspaceLive != nil {
		d.workspaceLive.FileChanged(sid, wd)
	}
	writeJSON(w, http.StatusOK, data)
}

func (d *Daemon) postWorkspaceApproveAll(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeError(w, http.StatusBadRequest, "no_workdir", "session has no workdir")
		return
	}
	var body struct {
		Message string `json:"message"`
	}
	if r.ContentLength > 0 {
		if err := readJSONLenient(r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	data, err := d.invokeWorkspace(r.Context(), "approve", wd, map[string]any{"paths": []string{}, "message": body.Message})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}
	if d.workspaceLive != nil {
		d.workspaceLive.FileChanged(sid, wd)
	}
	writeJSON(w, http.StatusOK, data)
}

const workspaceFileMaxBytes = 5 << 20

func (d *Daemon) getWorkspaceFile(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	rel := chi.URLParam(r, "*")
	if dec, derr := url.PathUnescape(rel); derr == nil {
		rel = dec
	}
	if strings.TrimSpace(rel) == "" {
		writeError(w, http.StatusBadRequest, "missing_path", "file path is required")
		return
	}
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeError(w, http.StatusBadRequest, "no_workdir", "session has no workdir")
		return
	}
	if isShadowRel(rel) {
		writeError(w, http.StatusForbidden, "forbidden_path", "path is daemon-internal")
		return
	}
	pp := workdir.NewPolicy(workdir.Options{Root: wd})
	abs, err := pp.Enforce(rel)
	if err != nil || isShadowRel(pp.Rel(abs)) {
		writeError(w, http.StatusForbidden, "forbidden_path", "path is outside workspace or daemon-internal")
		return
	}
	fi, err := os.Stat(abs)
	if err != nil && os.IsNotExist(err) {
		if moved, trashID, ok := resolveMoved(wd, filepath.ToSlash(rel)); ok {
			if trashID != "" {
				writeError(w, http.StatusGone, "in_trash", "this file is in the trash ("+trashID+")")
				return
			}
			if abs2, perr := pp.Enforce(moved); perr == nil {
				if fi2, serr := os.Stat(abs2); serr == nil {
					abs, fi, err = abs2, fi2, nil
				}
			}
		}
	}
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, "not_found", "no such file under the workspace")
			return
		}
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}
	if fi.IsDir() {
		writeError(w, http.StatusBadRequest, "is_dir", "path is a directory")
		return
	}

	if r.URL.Query().Get("link") == "1" {
		d.writeDownloadLink(w, chi.URLParam(r, "app_id"), sid, wd, abs)
		return
	}
	if r.URL.Query().Get("as") == "pdf" {
		d.serveOfficePDF(w, r, abs, fi)
		return
	}

	switch r.URL.Query().Get("raw") {
	case "1", "true", "yes":
		f, ferr := os.Open(abs)
		if ferr != nil {
			writeError(w, http.StatusInternalServerError, "workspace_error", ferr.Error())
			return
		}
		defer f.Close()
		ct := mime.TypeByExtension(filepath.Ext(abs))
		if ct == "" {
			var head [512]byte
			n, _ := f.Read(head[:])
			ct = http.DetectContentType(head[:n])
			if _, serr := f.Seek(0, io.SeekStart); serr != nil {
				writeError(w, http.StatusInternalServerError, "workspace_error", serr.Error())
				return
			}
		}
		w.Header().Set("Content-Type", ct)
		disposition := "inline"
		switch r.URL.Query().Get("download") {
		case "1", "true", "yes":
			disposition = "attachment"
		}
		if isActiveWebContent(ct, filepath.Ext(abs)) {
			disposition = "attachment"
			w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
		}
		w.Header().Set("Content-Disposition", formatContentDisposition(disposition, filepath.Base(abs)))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, filepath.Base(abs), fi.ModTime(), f)
		return
	}

	raw, truncated, err := readFileCapped(abs, workspaceFileMaxBytes)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}
	payload := map[string]any{"language": guessLanguage(rel)}
	if isBinaryContent(raw) {
		payload["content"] = ""
		payload["binary"] = true
	} else {
		payload["content"] = string(raw)
	}
	out := map[string]any{
		"path":      filepath.ToSlash(rel),
		"payload":   payload,
		"truncated": truncated,
	}
	switch r.URL.Query().Get("include_baseline") {
	case "1", "true", "yes":
		if dd, derr := d.invokeWorkspace(r.Context(), "diff", wd, map[string]any{"path": filepath.ToSlash(rel)}); derr == nil {
			if m, ok := dd.(map[string]any); ok {
				if u, ok := m["unified"].(string); ok && u != "" {
					out["unified_diff_pending"] = u
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

const workspaceSearchMaxHits = 2000

func (d *Daemon) getWorkspaceSearch(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	q := r.URL.Query().Get("q")
	if strings.TrimSpace(q) == "" {
		writeJSON(w, http.StatusOK, map[string]any{"hits": []any{}, "truncated": false})
		return
	}
	flag := func(name string) bool {
		switch r.URL.Query().Get(name) {
		case "1", "true", "yes":
			return true
		}
		return false
	}
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeJSON(w, http.StatusOK, map[string]any{"hits": []any{}, "truncated": false})
		return
	}

	body := q
	if !flag("regex") {
		body = regexp.QuoteMeta(q)
	}
	if flag("word") {
		body = `\b` + body + `\b`
	}
	if !flag("case") {
		body = "(?i)" + body
	}
	re, cerr := regexp.Compile(body)
	if cerr != nil {
		writeJSON(w, http.StatusOK, map[string]any{"hits": []any{}, "truncated": false, "regex_error": cerr.Error()})
		return
	}

	pp := workdir.NewPolicy(workdir.Options{Root: wd})
	ctx := workdir.WithPathPolicy(r.Context(), pp)
	ctx = tool.WithIdentity(ctx, tool.Identity{
		SessionID: sid,
		AppID:     chi.URLParam(r, "app_id"),
		UserID:    userIDOf(r.Context()),
	})
	args, _ := json.Marshal(map[string]any{
		"pattern": body, "path": ".", "output_mode": "content", "max_results": workspaceSearchMaxHits,
	})
	res, err := d.bus.Call(ctx, "filesystem", "grep", args)
	if err != nil || !res.Success {
		msg := "search failed"
		if err != nil {
			msg = err.Error()
		} else if res.Error != "" {
			msg = res.Error
		}
		writeError(w, http.StatusInternalServerError, "workspace_error", msg)
		return
	}

	rawData, _ := json.Marshal(res.Data)
	var gd struct {
		Matches []struct {
			File string `json:"file"`
			Line int    `json:"line"`
			Text string `json:"text"`
		} `json:"matches"`
		Truncated bool `json:"truncated"`
	}
	_ = json.Unmarshal(rawData, &gd)

	type hit struct {
		Path        string `json:"path"`
		Filename    string `json:"filename"`
		Line        int    `json:"line"`
		Column      int    `json:"column"`
		MatchLength int    `json:"match_length"`
		LineContent string `json:"line_content"`
	}
	hits := make([]hit, 0, len(gd.Matches))
	truncated := gd.Truncated
	for _, m := range gd.Matches {
		fname := filepath.ToSlash(m.File)
		if i := strings.LastIndex(fname, "/"); i >= 0 {
			fname = fname[i+1:]
		}
		for _, loc := range re.FindAllStringIndex(m.Text, -1) {
			if loc[1] == loc[0] {
				continue
			}
			hits = append(hits, hit{
				Path:        filepath.ToSlash(m.File),
				Filename:    fname,
				Line:        m.Line,
				Column:      utf8.RuneCountInString(m.Text[:loc[0]]) + 1,
				MatchLength: utf8.RuneCountInString(m.Text[loc[0]:loc[1]]),
				LineContent: m.Text,
			})
			if len(hits) >= workspaceSearchMaxHits {
				truncated = true
				break
			}
		}
		if len(hits) >= workspaceSearchMaxHits {
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits, "truncated": truncated})
}

func (d *Daemon) getWorkspaceFileHistory(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	rel := chi.URLParam(r, "filepath")
	if dec, derr := url.PathUnescape(rel); derr == nil {
		rel = dec
	}
	if strings.TrimSpace(rel) == "" {
		writeError(w, http.StatusBadRequest, "missing_path", "file path is required")
		return
	}
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeJSON(w, http.StatusOK, map[string]any{"revisions": []any{}})
		return
	}
	if isShadowRel(rel) {
		writeError(w, http.StatusForbidden, "forbidden_path", "path is daemon-internal")
		return
	}
	pp := workdir.NewPolicy(workdir.Options{Root: wd})
	if _, perr := pp.Enforce(rel); perr != nil {
		writeError(w, http.StatusForbidden, "forbidden_path", perr.Error())
		return
	}
	data, err := d.invokeWorkspace(r.Context(), "history", wd, map[string]any{"path": filepath.ToSlash(rel)})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (d *Daemon) postWorkspaceFileRevert(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	rel := chi.URLParam(r, "filepath")
	if dec, derr := url.PathUnescape(rel); derr == nil {
		rel = dec
	}
	if strings.TrimSpace(rel) == "" {
		writeError(w, http.StatusBadRequest, "missing_path", "file path is required")
		return
	}
	var body struct {
		Revision int `json:"revision"`
	}
	if err := readJSONLenient(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if body.Revision < 1 {
		writeError(w, http.StatusBadRequest, "bad_request", "revision must be >= 1")
		return
	}
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeError(w, http.StatusBadRequest, "no_workdir", "session has no workdir")
		return
	}
	if isShadowRel(rel) {
		writeError(w, http.StatusForbidden, "forbidden_path", "path is daemon-internal")
		return
	}
	pp := workdir.NewPolicy(workdir.Options{Root: wd})
	if _, perr := pp.Enforce(rel); perr != nil {
		writeError(w, http.StatusForbidden, "forbidden_path", perr.Error())
		return
	}
	data, err := d.invokeWorkspace(r.Context(), "revert", wd, map[string]any{"path": filepath.ToSlash(rel), "revision": body.Revision})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}
	if d.workspaceLive != nil {
		d.workspaceLive.FileChanged(sid, wd)
	}
	writeJSON(w, http.StatusOK, data)
}

func (d *Daemon) getWorkspaceHistory(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeJSON(w, http.StatusOK, map[string]any{"commits": []any{}})
		return
	}
	data, err := d.invokeWorkspace(r.Context(), "log", wd, nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (d *Daemon) postWorkspaceRevert(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeError(w, http.StatusBadRequest, "no_workdir", "session has no workdir")
		return
	}
	var body struct {
		Sha   string   `json:"sha"`
		Paths []string `json:"paths"`
	}
	if err := readJSONLenient(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if strings.TrimSpace(body.Sha) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "sha is required")
		return
	}
	pp := workdir.NewPolicy(workdir.Options{Root: wd})
	clean := make([]string, 0, len(body.Paths))
	for _, p := range body.Paths {
		if isShadowRel(p) {
			writeError(w, http.StatusForbidden, "forbidden_path", "path is daemon-internal")
			return
		}
		abs, perr := pp.Enforce(p)
		if perr != nil || isShadowRel(pp.Rel(abs)) {
			writeError(w, http.StatusForbidden, "forbidden_path", "path is outside workspace or daemon-internal")
			return
		}
		clean = append(clean, filepath.ToSlash(p))
	}
	data, err := d.invokeWorkspace(r.Context(), "revert_commit", wd, map[string]any{"sha": body.Sha, "paths": clean})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}
	if d.workspaceLive != nil {
		d.workspaceLive.FileChanged(sid, wd)
	}
	writeJSON(w, http.StatusOK, data)
}

func (d *Daemon) putWorkspaceFile(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	rel := chi.URLParam(r, "*")
	if dec, derr := url.PathUnescape(rel); derr == nil {
		rel = dec
	}
	if strings.TrimSpace(rel) == "" {
		writeError(w, http.StatusBadRequest, "missing_path", "file path is required")
		return
	}
	if isShadowRel(rel) {
		writeError(w, http.StatusForbidden, "forbidden_path", "path is daemon-internal")
		return
	}
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeError(w, http.StatusBadRequest, "no_workdir", "session has no workdir")
		return
	}
	var body struct {
		Content    string `json:"content"`
		ContentB64 string `json:"content_b64"`
	}
	if err := readJSONLenient(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	pp := workdir.NewPolicy(workdir.Options{Root: wd})
	abs, perr := pp.Enforce(rel)
	if perr != nil {
		writeError(w, http.StatusForbidden, "forbidden_path", perr.Error())
		return
	}

	if body.ContentB64 != "" {
		raw, derr := base64.StdEncoding.DecodeString(body.ContentB64)
		if derr != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid content_b64")
			return
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
			return
		}
		tmp := abs + ".tide-upload"
		if err := os.WriteFile(tmp, raw, 0o644); err != nil {
			writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
			return
		}
		if err := os.Rename(tmp, abs); err != nil {
			_ = os.Remove(tmp)
			writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
			return
		}
		recordAuthors(wd, userAuthor(userIDOf(r.Context())), filepath.ToSlash(rel))
		if d.workspaceLive != nil {
			d.workspaceLive.FileChanged(sid, wd, filepath.ToSlash(rel))
		}
		writeJSON(w, http.StatusOK, map[string]any{"path": filepath.ToSlash(rel), "bytes": len(raw)})
		return
	}

	ctx := workdir.WithPathPolicy(r.Context(), pp)
	ctx = tool.WithIdentity(ctx, tool.Identity{
		SessionID: sid,
		AppID:     chi.URLParam(r, "app_id"),
		UserID:    userIDOf(r.Context()),
	})
	if d.workspaceLive != nil {
		ctx = tool.WithFileChangeNotifier(ctx, d.workspaceLive)
	}
	args, _ := json.Marshal(map[string]any{"path": filepath.ToSlash(rel), "content": body.Content})
	res, err := d.bus.Call(ctx, "filesystem", "write", args)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}
	if !res.Success {
		writeError(w, http.StatusBadRequest, "write_failed", res.Error)
		return
	}
	recordAuthors(wd, userAuthor(userIDOf(r.Context())), filepath.ToSlash(rel))
	writeJSON(w, http.StatusOK, map[string]any{"path": filepath.ToSlash(rel), "bytes": len(body.Content)})
}

const workspaceTreeMaxPerLevel = 5000

func (d *Daemon) getWorkspaceTree(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	rel := strings.TrimSpace(r.URL.Query().Get("path"))
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeJSON(w, http.StatusOK, map[string]any{"path": "", "entries": []any{}, "truncated": false})
		return
	}

	abs := wd
	relSlash := ""
	if rel == "" || rel == "." {
		d.ensureChannelFoldersFor(r.Context(), sid, wd)
	}
	if rel != "" && rel != "." {
		if isShadowRel(rel) {
			writeError(w, http.StatusForbidden, "forbidden_path", "path is daemon-internal")
			return
		}
		pp := workdir.NewPolicy(workdir.Options{Root: wd})
		resolved, perr := pp.Enforce(rel)
		if perr != nil {
			writeError(w, http.StatusForbidden, "forbidden_path", perr.Error())
			return
		}
		abs = resolved
		relSlash = filepath.ToSlash(rel)
	}

	fi, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, "not_found", "no such directory under the workspace")
			return
		}
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}
	if !fi.IsDir() {
		writeError(w, http.StatusBadRequest, "not_dir", "path is not a directory")
		return
	}

	ents, err := os.ReadDir(abs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
		return
	}

	type treeEntry struct {
		Name       string      `json:"name"`
		Path       string      `json:"path"`
		Type       string      `json:"type"`
		Size       int64       `json:"size,omitempty"`
		Modified   string      `json:"modified,omitempty"`
		Project    bool        `json:"project,omitempty"`
		ModifiedBy *fileAuthor `json:"modified_by,omitempty"`
		CreatedBy  *fileAuthor `json:"created_by,omitempty"`
	}
	authors := readAuthors(wd)
	entries := make([]treeEntry, 0, len(ents))
	truncated := false
	for _, e := range ents {
		name := e.Name()
		isDir := e.IsDir()
		if isDir && (filesystem.IsNoiseDir(name) || name == ".tide") {
			continue
		}
		childRel := name
		if relSlash != "" {
			childRel = relSlash + "/" + name
		}
		typ := "file"
		if isDir {
			typ = "dir"
		}
		entry := treeEntry{Name: name, Path: childRel, Type: typ}
		if info, ierr := e.Info(); ierr == nil {
			entry.Modified = info.ModTime().UTC().Format(time.RFC3339)
			if !isDir {
				entry.Size = info.Size()
			}
		}
		if isDir {
			entry.Project = isCodeProject(filepath.Join(abs, name))
		} else if rec, ok := authors[childRel]; ok {
			entry.ModifiedBy, entry.CreatedBy = rec.ModifiedBy, rec.CreatedBy
		}
		entries = append(entries, entry)
		if len(entries) >= workspaceTreeMaxPerLevel {
			truncated = true
			break
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		di, dj := entries[i].Type == "dir", entries[j].Type == "dir"
		if di != dj {
			return di
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	writeJSON(w, http.StatusOK, map[string]any{"path": relSlash, "entries": entries, "truncated": truncated})
}

func readFileCapped(abs string, cap int64) (data []byte, truncated bool, err error) {
	f, err := os.Open(abs)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	buf := make([]byte, cap+1)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, false, err
	}
	if int64(n) > cap {
		return buf[:cap], true, nil
	}
	return buf[:n], false, nil
}

func isShadowRel(rel string) bool {
	s := strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/")
	s = strings.TrimLeft(s, "/")
	s = filepath.ToSlash(filepath.Clean(s))
	for _, prefix := range []string{".tide", ".tide-git", ".appdb"} {
		if s == prefix || strings.HasPrefix(s, prefix+"/") {
			return true
		}
	}
	return false
}

func isBinaryContent(data []byte) bool {
	head := data
	if len(head) > 8192 {
		head = head[:8192]
	}
	return bytes.IndexByte(head, 0) >= 0
}

func guessLanguage(path string) string {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
	switch ext {
	case "ts", "tsx":
		return "typescript"
	case "js", "jsx", "mjs", "cjs":
		return "javascript"
	case "py":
		return "python"
	case "go":
		return "go"
	case "rs":
		return "rust"
	case "json":
		return "json"
	case "yaml", "yml":
		return "yaml"
	case "md", "mdx":
		return "markdown"
	case "html", "htm":
		return "html"
	case "css":
		return "css"
	case "scss":
		return "scss"
	case "sh", "bash":
		return "shell"
	case "java":
		return "java"
	case "c", "h":
		return "c"
	case "cpp", "hpp", "cc":
		return "cpp"
	case "sql":
		return "sql"
	case "toml":
		return "toml"
	case "xml":
		return "xml"
	default:
		return ""
	}
}

func (d *Daemon) workspaceFileOp(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	wd, err := d.sessionWorkdir(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if wd == "" {
		writeError(w, http.StatusBadRequest, "no_workdir", "session has no workdir")
		return
	}
	var req struct {
		Op   string `json:"op"`
		Path string `json:"path"`
		To   string `json:"to"`
	}
	if err := readJSONLenient(r, &req); err != nil || strings.TrimSpace(req.Path) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "op and path are required")
		return
	}
	rel := filepath.ToSlash(strings.TrimSpace(req.Path))
	if isShadowRel(rel) {
		writeError(w, http.StatusForbidden, "forbidden_path", "path is daemon-internal")
		return
	}
	pp := workdir.NewPolicy(workdir.Options{Root: wd})
	abs, perr := pp.Enforce(rel)
	if perr != nil {
		writeError(w, http.StatusForbidden, "forbidden_path", perr.Error())
		return
	}
	changed := []string{rel}
	switch req.Op {
	case "create":
		if _, serr := os.Stat(abs); serr == nil {
			writeError(w, http.StatusConflict, "exists", rel+" already exists")
			return
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			writeError(w, http.StatusInternalServerError, "op_failed", err.Error())
			return
		}
		if err := os.WriteFile(abs, nil, 0o644); err != nil {
			writeError(w, http.StatusInternalServerError, "op_failed", err.Error())
			return
		}
	case "mkdir":
		if err := os.MkdirAll(abs, 0o755); err != nil {
			writeError(w, http.StatusInternalServerError, "op_failed", err.Error())
			return
		}
	case "rename":
		to := filepath.ToSlash(strings.TrimSpace(req.To))
		if to == "" || isShadowRel(to) {
			writeError(w, http.StatusBadRequest, "bad_request", "valid `to` is required")
			return
		}
		absTo, terr := pp.Enforce(to)
		if terr != nil {
			writeError(w, http.StatusForbidden, "forbidden_path", terr.Error())
			return
		}
		if _, serr := os.Stat(absTo); serr == nil {
			writeError(w, http.StatusConflict, "exists", to+" already exists")
			return
		}
		if err := os.MkdirAll(filepath.Dir(absTo), 0o755); err != nil {
			writeError(w, http.StatusInternalServerError, "op_failed", err.Error())
			return
		}
		if err := os.Rename(abs, absTo); err != nil {
			writeError(w, http.StatusInternalServerError, "op_failed", err.Error())
			return
		}
		moveAuthors(wd, rel, to)
		recordMove(wd, rel, to)
		changed = append(changed, to)
	case "delete":
		if _, serr := os.Stat(abs); serr != nil {
			writeError(w, http.StatusNotFound, "not_found", rel+" does not exist")
			return
		}
		if err := moveToTrash(wd, rel, abs); err != nil {
			writeError(w, http.StatusInternalServerError, "op_failed", err.Error())
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "op must be create|mkdir|rename|delete")
		return
	}
	if req.Op == "create" || req.Op == "mkdir" {
		recordAuthors(wd, userAuthor(userIDOf(r.Context())), rel)
	}
	if d.workspaceLive != nil {
		d.workspaceLive.FileChanged(sid, wd, changed...)
	}
	writeJSON(w, http.StatusOK, map[string]any{"op": req.Op, "path": rel, "to": req.To})
}

var codeProjectMarkers = []string{"package.json", "go.mod", "pyproject.toml", "requirements.txt", "Cargo.toml", "composer.json", "pom.xml", "build.gradle", "Gemfile", ".git"}

func isCodeProject(dir string) bool {
	for _, m := range codeProjectMarkers {
		if _, err := os.Stat(filepath.Join(dir, m)); err == nil {
			return true
		}
	}
	return false
}
