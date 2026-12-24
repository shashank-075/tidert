package server

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/workdir"
)

const (
	v1FilesMax       = 500
	v1FileDepthMax   = 8
	v1FileContentMax = 200 * 1024
)

var v1SkippedDirs = map[string]bool{
	"node_modules": true,
	"__pycache__":  true,
	"venv":         true,
	".venv":        true,
	".next":        true,
	".nuxt":        true,
	".turbo":       true,
	".gradle":      true,
	".pnpm-store":  true,
	".yarn":        true,
	".tide":        true,
	".tide-bin":    true,
	".tide-data":   true,
	".tide-work":   true,
}

var v1GzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		return w
	},
}

func v1OKCompressed(w http.ResponseWriter, r *http.Request, status int, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		v1OK(w, status, body)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if len(raw) >= 2048 && r != nil && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Vary", "Accept-Encoding")
		w.WriteHeader(status)
		gz := v1GzipWriterPool.Get().(*gzip.Writer)
		gz.Reset(w)
		_, _ = gz.Write(raw)
		_ = gz.Close()
		gz.Reset(io.Discard)
		v1GzipWriterPool.Put(gz)
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(raw)
	_, _ = w.Write([]byte("\n"))
}

type v1File struct {
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	Type       string `json:"type"`
	ModifiedAt string `json:"modified_at"`
}

var v1TextTypes = map[string]string{
	".ts": "text/typescript", ".tsx": "text/typescript", ".mts": "text/typescript", ".cts": "text/typescript",
	".js": "text/javascript", ".jsx": "text/javascript", ".mjs": "text/javascript", ".cjs": "text/javascript",
	".go": "text/x-go", ".py": "text/x-python", ".rs": "text/x-rust", ".java": "text/x-java",
	".kt": "text/x-kotlin", ".kts": "text/x-kotlin", ".scala": "text/x-scala", ".swift": "text/x-swift",
	".c": "text/x-c", ".h": "text/x-c", ".cpp": "text/x-c++", ".cc": "text/x-c++", ".cxx": "text/x-c++",
	".hpp": "text/x-c++", ".hh": "text/x-c++", ".cs": "text/x-csharp", ".m": "text/x-objective-c",
	".rb": "text/x-ruby", ".php": "text/x-php", ".pl": "text/x-perl", ".lua": "text/x-lua",
	".dart": "text/x-dart", ".ex": "text/x-elixir", ".exs": "text/x-elixir", ".erl": "text/x-erlang",
	".hs": "text/x-haskell", ".ml": "text/x-ocaml", ".clj": "text/x-clojure", ".r": "text/x-r",
	".zig": "text/x-zig", ".sh": "text/x-shellscript", ".bash": "text/x-shellscript", ".zsh": "text/x-shellscript",
	".ps1": "text/x-powershell", ".sql": "text/x-sql", ".proto": "text/x-protobuf", ".graphql": "text/x-graphql",
	".gql": "text/x-graphql", ".tf": "text/x-terraform", ".vue": "text/x-vue", ".svelte": "text/x-svelte",
	".html": "text/html", ".htm": "text/html", ".css": "text/css", ".scss": "text/x-scss", ".sass": "text/x-sass",
	".less": "text/x-less", ".xml": "text/xml", ".svg": "image/svg+xml", ".md": "text/markdown", ".mdx": "text/markdown",
	".markdown": "text/markdown", ".txt": "text/plain", ".log": "text/plain", ".csv": "text/csv", ".tsv": "text/tab-separated-values",
	".json": "application/json", ".jsonl": "application/jsonl", ".yaml": "application/yaml", ".yml": "application/yaml",
	".toml": "application/toml", ".ini": "text/plain", ".cfg": "text/plain", ".conf": "text/plain", ".env": "text/plain",
	".lock": "text/plain", ".gitignore": "text/plain", ".dockerignore": "text/plain", ".editorconfig": "text/plain",
	".dockerfile": "text/x-dockerfile",
}

var v1TextNames = map[string]string{
	"dockerfile": "text/x-dockerfile", "makefile": "text/x-makefile", "license": "text/plain", "readme": "text/plain",
}

func v1FileType(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if t, ok := v1TextTypes[ext]; ok {
		return t
	}
	if t, ok := v1TextNames[strings.ToLower(filepath.Base(name))]; ok {
		return t
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return strings.SplitN(t, ";", 2)[0]
	}
	return "application/octet-stream"
}

func (d *Daemon) v1ConversationFiles(w http.ResponseWriter, r *http.Request) {
	sid, _, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	if len(query) > 200 {
		v1Invalid(w, r, "q", "at most 200 characters")
		return
	}
	wd := d.sessionFolder(sid)
	files, truncated := v1WalkWorkspaceFiles(wd, query)
	out := map[string]any{
		"conversation": v1PublicID(sid),
		"data":         files,
		"files":        files,
		"truncated":    truncated,
		"next_cursor":  nil,
	}
	if p := v1PrincipalOf(r.Context()); wd != "" && d.v1PrincipalAllowsWorkdir(r.Context(), p) {
		if gitInfo := v1InspectGitRepo(wd); gitInfo != nil {
			out["git"] = gitInfo
		}
	}
	v1OKCompressed(w, r, http.StatusOK, out)
}

func v1ValidRelativeFilePath(rel string) (string, bool) {
	rel = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/")
	if rel == "" || len(rel) > 1024 || strings.ContainsRune(rel, 0) || isShadowRel(rel) || strings.Count(rel, "/") > v1FileDepthMax {
		return "", false
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") {
			return "", false
		}
	}
	return rel, true
}

func (d *Daemon) v1ConversationFile(w http.ResponseWriter, r *http.Request, rel string) (sid, app, abs string, info os.FileInfo, ok bool) {
	sid, app, ok = d.v1Conversation(w, r)
	if !ok {
		return
	}
	ok = false
	notFound := v1Problem{Status: http.StatusNotFound, Code: "file_not_found", Message: "no file with this path in this conversation"}
	cleanRel, valid := v1ValidRelativeFilePath(rel)
	if !valid {
		v1Fail(w, r, notFound)
		return
	}
	wd := d.sessionFolder(sid)
	if wd == "" {
		v1Fail(w, r, notFound)
		return
	}
	var err error
	if abs, err = workdir.NewPolicy(workdir.Options{Root: wd}).Enforce(cleanRel); err != nil {
		v1Fail(w, r, notFound)
		return
	}
	if info, err = os.Stat(abs); err != nil || !info.Mode().IsRegular() {
		v1Fail(w, r, notFound)
		return
	}
	return sid, app, abs, info, true
}

func (d *Daemon) v1ReadConversationFile(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	_, _, abs, info, ok := d.v1ConversationFile(w, r, rel)
	if !ok {
		return
	}
	if info.Size() > v1FileContentMax {
		v1Fail(w, r, v1Problem{Status: http.StatusRequestEntityTooLarge, Code: "file_too_large", Message: "this file is too large to read here; ask for a download link"})
		return
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	if isBinaryContent(data) || !utf8.Valid(data) {
		v1Fail(w, r, v1Problem{Status: http.StatusUnsupportedMediaType, Code: "binary_file", Message: "this file is not text; ask for a download link"})
		return
	}
	v1OK(w, http.StatusOK, map[string]any{"path": rel, "size": info.Size(), "type": v1FileType(abs), "content": string(data)})
}

func (d *Daemon) v1WriteConversationFile(w http.ResponseWriter, r *http.Request) {
	sid, app, ok := d.v1Conversation(w, r)
	if !ok || v1RefuseRun(w, r, sid, "write files in") {
		return
	}
	cleanRel, valid := v1ValidRelativeFilePath(r.URL.Query().Get("path"))
	if !valid {
		v1Invalid(w, r, "path", "a relative file path without hidden segments")
		return
	}
	wd := d.sessionFolder(sid)
	if wd == "" {
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "no_workspace", Message: "this conversation has no workspace"})
		return
	}
	var payload []byte
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		var in struct {
			Content string `json:"content"`
		}
		if !v1Decode(w, r, &in) {
			return
		}
		if len(in.Content) > v1FileContentMax {
			v1Fail(w, r, v1Problem{Status: http.StatusRequestEntityTooLarge, Code: "file_too_large", Message: "content exceeds 200 KB"})
			return
		}
		payload = []byte(in.Content)
	} else {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, v1FileContentMax))
		if err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusRequestEntityTooLarge, Code: "file_too_large", Message: "content exceeds 200 KB"})
			return
		}
		payload = raw
	}
	pp := workdir.NewPolicy(workdir.Options{Root: wd})
	if abs, err := pp.Enforce(cleanRel); err != nil || isShadowRel(pp.Rel(abs)) {
		v1Invalid(w, r, "path", "path is outside the conversation workspace")
		return
	}
	root, err := os.OpenRoot(wd)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	defer root.Close()
	osRel := filepath.FromSlash(cleanRel)
	if dir := filepath.Dir(osRel); dir != "." && dir != "" {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			v1Invalid(w, r, "path", "cannot create parent folder")
			return
		}
	}
	_, statErr := root.Stat(osRel)
	existed := statErr == nil
	if err := root.WriteFile(osRel, payload, 0o644); err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	sum := sha256.Sum256(payload)
	hashHex := hex.EncodeToString(sum[:])
	baseline := ""
	if existed {
		baseline = "prior"
	}
	if d.sessionStore != nil {
		_, _ = d.sessionStore.Append(r.Context(), sessionstore.Event{
			Type:      sessionstore.EventWorkspaceWrite,
			SessionID: sid,
			AppID:     app,
			UserID:    v1Caller(v1PrincipalOf(r.Context())),
			Workspace: &sessionstore.WorkspacePayload{
				Path:         cleanRel,
				ContentHash:  hashHex,
				BaselineHash: baseline,
				Bytes:        int64(len(payload)),
				Operation:    "write",
			},
		})
	}
	status := http.StatusOK
	if !existed {
		status = http.StatusCreated
	}
	v1OK(w, status, map[string]any{
		"path":        cleanRel,
		"size":        len(payload),
		"type":        v1FileType(cleanRel),
		"modified_at": time.Now().UTC().Format(time.RFC3339),
	})
}

func (d *Daemon) v1ConversationFileOp(w http.ResponseWriter, r *http.Request) {
	sid, app, ok := d.v1Conversation(w, r)
	if !ok || v1RefuseRun(w, r, sid, "modify files in") {
		return
	}
	var req struct {
		Op   string `json:"op"`
		Path string `json:"path"`
		To   string `json:"to"`
	}
	if !v1Decode(w, r, &req) {
		return
	}
	if req.Op != "delete" && req.Op != "move" {
		v1Invalid(w, r, "op", "delete or move")
		return
	}
	cleanSrc, valid := v1ValidRelativeFilePath(req.Path)
	if !valid {
		v1Invalid(w, r, "path", "a relative file path without hidden segments")
		return
	}
	wd := d.sessionFolder(sid)
	if wd == "" {
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "no_workspace", Message: "this conversation has no workspace"})
		return
	}
	pp := workdir.NewPolicy(workdir.Options{Root: wd})
	if abs, err := pp.Enforce(cleanSrc); err != nil || isShadowRel(pp.Rel(abs)) {
		v1Invalid(w, r, "path", "path is outside the conversation workspace")
		return
	}
	root, err := os.OpenRoot(wd)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	defer root.Close()
	osSrc := filepath.FromSlash(cleanSrc)
	info, serr := root.Stat(osSrc)
	if serr != nil || !info.Mode().IsRegular() {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "file_not_found", Message: "no file with this path in this conversation"})
		return
	}
	caller := v1Caller(v1PrincipalOf(r.Context()))
	if req.Op == "delete" {
		if err := root.Remove(osSrc); err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
			return
		}
		if d.sessionStore != nil {
			_, _ = d.sessionStore.Append(r.Context(), sessionstore.Event{
				Type:      sessionstore.EventWorkspaceDelete,
				SessionID: sid,
				AppID:     app,
				UserID:    caller,
				Workspace: &sessionstore.WorkspacePayload{Path: cleanSrc, Operation: "delete"},
			})
		}
		v1OK(w, http.StatusOK, map[string]any{"op": "delete", "path": cleanSrc, "deleted": true})
		return
	}
	cleanDst, validDst := v1ValidRelativeFilePath(req.To)
	if !validDst {
		v1Invalid(w, r, "to", "a relative destination file path without hidden segments")
		return
	}
	if absDst, err := pp.Enforce(cleanDst); err != nil || isShadowRel(pp.Rel(absDst)) {
		v1Invalid(w, r, "to", "destination is outside the conversation workspace")
		return
	}
	osDst := filepath.FromSlash(cleanDst)
	if dir := filepath.Dir(osDst); dir != "." && dir != "" {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			v1Invalid(w, r, "to", "cannot create destination folder")
			return
		}
	}
	if err := root.Rename(osSrc, osDst); err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	if d.sessionStore != nil {
		_, _ = d.sessionStore.Append(r.Context(), sessionstore.Event{
			Type:      sessionstore.EventWorkspaceDelete,
			SessionID: sid,
			AppID:     app,
			UserID:    caller,
			Workspace: &sessionstore.WorkspacePayload{Path: cleanSrc, Operation: "delete"},
		})
		_, _ = d.sessionStore.Append(r.Context(), sessionstore.Event{
			Type:      sessionstore.EventWorkspaceWrite,
			SessionID: sid,
			AppID:     app,
			UserID:    caller,
			Workspace: &sessionstore.WorkspacePayload{Path: cleanDst, Bytes: info.Size(), Operation: "move"},
		})
	}
	v1OK(w, http.StatusOK, map[string]any{"op": "move", "path": cleanSrc, "to": cleanDst})
}

func (d *Daemon) v1ConversationFileLink(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if !v1Decode(w, r, &in) {
		return
	}
	sid, app, abs, info, ok := d.v1ConversationFile(w, r, in.Path)
	if !ok {
		return
	}
	rel, err := filepath.Rel(d.sessionFolder(sid), abs)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	v1OK(w, http.StatusOK, map[string]any{
		"path": filepath.ToSlash(rel), "size": info.Size(), "type": v1FileType(abs),
		"url": d.downloadLink(app, sid, filepath.ToSlash(rel), time.Now()), "expires_in": int(downloadLinkTTL.Seconds()),
	})
}

func v1NormalizeWorkspaceDiff(data any) any {
	m, ok := data.(map[string]any)
	if !ok {
		return data
	}
	if unified, hasSingle := m["unified"].(string); hasSingle {
		out := make(map[string]any, len(m)+2)
		for k, v := range m {
			out[k] = v
		}
		out["diff"] = unified
		if ins, ok := m["insertions"]; ok {
			out["additions"] = ins
		}
		return out
	}
	rawFiles, hasFiles := m["files"].([]map[string]any)
	if !hasFiles {
		return m
	}
	files := make([]map[string]any, 0, len(rawFiles))
	var combined []string
	for _, entry := range rawFiles {
		item := make(map[string]any, 6)
		for k, v := range entry {
			if k == "unified_diff_pending" || k == "insertions_pending" || k == "deletions_pending" {
				continue
			}
			item[k] = v
		}
		unified, _ := entry["unified_diff_pending"].(string)
		item["diff"] = unified
		if ins, ok := entry["insertions_pending"]; ok {
			item["additions"] = ins
		}
		if del, ok := entry["deletions_pending"]; ok {
			item["deletions"] = del
		}
		if unified != "" && entry["validation"] != "approved" {
			combined = append(combined, strings.TrimRight(unified, "\n"))
		}
		files = append(files, item)
	}
	out := make(map[string]any, len(m)+4)
	for k, v := range m {
		if k == "files" {
			continue
		}
		out[k] = v
	}
	out["data"] = files
	out["files"] = files
	out["diff"] = strings.Join(combined, "\n")
	out["next_cursor"] = nil
	return out
}

func (d *Daemon) v1ConversationFilesDiff(w http.ResponseWriter, r *http.Request) {
	sid, _, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	wd := d.sessionFolder(sid)
	if wd == "" {
		v1OK(w, http.StatusOK, map[string]any{"data": []any{}, "files": []any{}, "diff": "", "count": 0, "next_cursor": nil})
		return
	}
	if rawPath := strings.TrimSpace(r.URL.Query().Get("path")); rawPath != "" {
		cleanRel, valid := v1ValidRelativeFilePath(rawPath)
		if !valid {
			v1Invalid(w, r, "path", "a relative file path without hidden segments")
			return
		}
		pp := workdir.NewPolicy(workdir.Options{Root: wd})
		if abs, err := pp.Enforce(cleanRel); err != nil || isShadowRel(pp.Rel(abs)) {
			v1Invalid(w, r, "path", "path is outside the conversation workspace")
			return
		}
		data, err := d.invokeWorkspace(r.Context(), "diff", wd, map[string]any{"path": cleanRel})
		if err != nil {
			v1OK(w, http.StatusOK, map[string]any{"path": cleanRel, "diff": "", "unified": "", "additions": 0, "deletions": 0})
			return
		}
		v1OKCompressed(w, r, http.StatusOK, v1NormalizeWorkspaceDiff(data))
		return
	}
	data, err := d.invokeWorkspace(r.Context(), "changes", wd, map[string]any{"include_diffs": true})
	if err != nil {
		v1OK(w, http.StatusOK, map[string]any{"data": []any{}, "files": []any{}, "diff": "", "count": 0, "next_cursor": nil})
		return
	}
	v1OKCompressed(w, r, http.StatusOK, v1NormalizeWorkspaceDiff(data))
}

func (d *Daemon) v1ConversationFilesReview(w http.ResponseWriter, r *http.Request) {
	sid, _, ok := d.v1Conversation(w, r)
	if !ok || v1RefuseRun(w, r, sid, "review files in") {
		return
	}
	var req struct {
		Action   string   `json:"action"`
		Path     string   `json:"path"`
		Paths    []string `json:"paths"`
		Message  string   `json:"message"`
		Revision int      `json:"revision"`
		All      bool     `json:"all"`
	}
	if !v1Decode(w, r, &req) {
		return
	}
	action := req.Action
	if action == "accept" {
		action = "approve"
	}
	switch action {
	case "approve", "reject", "commit", "revert":
	default:
		v1Invalid(w, r, "action", "approve, reject, commit or revert")
		return
	}
	wd := d.sessionFolder(sid)
	if wd == "" {
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "no_workspace", Message: "this conversation has no workspace"})
		return
	}
	pp := workdir.NewPolicy(workdir.Options{Root: wd})
	rawPaths := append([]string{}, req.Paths...)
	if strings.TrimSpace(req.Path) != "" {
		rawPaths = append(rawPaths, req.Path)
	}
	cleanPaths := make([]string, 0, len(rawPaths))
	for _, p := range rawPaths {
		cleanRel, valid := v1ValidRelativeFilePath(p)
		if !valid {
			v1Invalid(w, r, "paths", "relative file paths without hidden segments")
			return
		}
		if abs, err := pp.Enforce(cleanRel); err != nil || isShadowRel(pp.Rel(abs)) {
			v1Invalid(w, r, "paths", "path is outside the conversation workspace")
			return
		}
		cleanPaths = append(cleanPaths, cleanRel)
	}
	extra := map[string]any{"paths": cleanPaths, "message": req.Message}
	if action == "reject" {
		if len(cleanPaths) == 0 && !req.All {
			v1Invalid(w, r, "paths", "name the paths to reject, or send all: true to reject every pending change")
			return
		}
		extra["all"] = req.All
	}
	if action == "revert" {
		if len(cleanPaths) != 1 {
			v1Invalid(w, r, "path", "a single relative file path is required for revert")
			return
		}
		if req.Revision < 1 {
			v1Invalid(w, r, "revision", "a 1-based revision is required for revert")
			return
		}
		extra = map[string]any{"path": cleanPaths[0], "revision": req.Revision}
	}
	data, err := d.invokeWorkspace(r.Context(), action, wd, extra)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "workspace_review_failed", Message: err.Error()})
		return
	}
	if d.workspaceLive != nil {
		d.workspaceLive.FileChanged(sid, wd)
	}
	v1OK(w, http.StatusOK, data)
}

func (d *Daemon) v1ConversationFileHistory(w http.ResponseWriter, r *http.Request) {
	sid, _, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	rel, valid := v1ValidRelativeFilePath(r.URL.Query().Get("path"))
	if !valid {
		v1Invalid(w, r, "path", "a relative file path without hidden segments")
		return
	}
	out := map[string]any{"path": rel, "data": []any{}}
	wd := d.sessionFolder(sid)
	if wd == "" {
		v1OK(w, http.StatusOK, out)
		return
	}
	data, err := d.invokeWorkspace(r.Context(), "history", wd, map[string]any{"path": rel})
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "workspace_review_failed", Message: err.Error()})
		return
	}
	raw, _ := json.Marshal(data)
	var got struct {
		Revisions []struct {
			Revision   int    `json:"revision"`
			Message    string `json:"message"`
			ApprovedAt int64  `json:"approved_at"`
			Ins        int    `json:"tokens_delta_ins"`
			Del        int    `json:"tokens_delta_del"`
			Bytes      int    `json:"bytes"`
		} `json:"revisions"`
	}
	_ = json.Unmarshal(raw, &got)
	revisions := make([]map[string]any, 0, len(got.Revisions))
	for _, rv := range got.Revisions {
		row := map[string]any{"revision": rv.Revision, "message": rv.Message, "additions": rv.Ins, "deletions": rv.Del}
		if rv.ApprovedAt > 0 {
			row["approved_at"] = v1Time(time.Unix(rv.ApprovedAt, 0))
		}
		if rv.Bytes > 0 {
			row["size"] = rv.Bytes
		}
		revisions = append(revisions, row)
	}
	out["data"] = revisions
	v1OK(w, http.StatusOK, out)
}
