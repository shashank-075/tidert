package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

// copyDirTree copies every file under src into an already-created, empty
// dst directory, so a session fork's workdir starts as a real, independent
// copy of its parent's instead of aliasing the same directory on disk.
func copyDirTree(src, dst string) error {
	if fi, err := os.Stat(src); err != nil || !fi.IsDir() {
		return nil
	}
	return os.CopyFS(dst, os.DirFS(src))
}

func (d *Daemon) renameSession(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	appID := chi.URLParam(r, "app_id")
	userID := userIDOf(r.Context())

	state, err := d.requireOwnedSession(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}

	var req struct {
		Title string `json:"title"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "title is required")
		return
	}

	ctxApp, cancel := appendCtx(r.Context())
	defer cancel()
	if _, err := d.sessionStore.AppendDurable(ctxApp, sessionstore.Event{
		Type:      sessionstore.EventSessionRenamed,
		SessionID: sid,
		AppID:     appID,
		UserID:    userID,
		Meta:      &sessionstore.MetaPayload{Title: title},
	}); err != nil {
		writeError(w, appendErrStatus(err), "append_failed", err.Error())
		return
	}
	if err := d.sessionStore.SyncMetaToDisk(sid); err != nil {
		d.logger.Warn("renameSession: sync meta failed", "sid", sid, "err", err.Error())
	}

	state.RLock()
	wd := state.Workdir
	startedNano := state.StartedAtNano
	state.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id": sid,
		"title":      title,
		"workdir":    wd,
		"started_at": time.Unix(0, startedNano).UTC().Format(time.RFC3339Nano),
		"updated_at": time.Now().UTC().Format(time.RFC3339Nano),
	})
}

func (d *Daemon) forkSession(w http.ResponseWriter, r *http.Request) {
	srcSid := sessionIDParam(r)
	appID := chi.URLParam(r, "app_id")
	userID := userIDOf(r.Context())

	src, err := d.requireOwnedSession(r.Context(), srcSid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	src.RLock()
	srcTitle := src.Title
	workspace := src.Workspace
	workdir := src.Workdir
	src.RUnlock()

	var beforeSeq uint64
	if v := r.URL.Query().Get("before_seq"); v != "" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil {
			beforeSeq = n
		}
	}

	jres, err := sessionstore.ReadJSONL(d.sessionPaths.EventsFile(srcSid), sessionstore.JSONLBestEffort, "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "read_failed", err.Error())
		return
	}

	newSid := uuid.NewString()

	// A "fixed" or bundle-relative workdir resolves to the SAME path
	// regardless of session id - that's the whole point of those modes, so
	// the fork correctly keeps sharing it. Only "auto" mode is genuinely
	// per-session (keyed by session id under ~/.tide/workdirs/...); for
	// that case alone, give the fork its own directory and copy the
	// parent's files into it, so a fork is actually independent of its
	// parent instead of aliasing the same directory on disk. Best-effort:
	// any failure here falls back to the old behavior (share the parent's
	// workdir) rather than failing the fork itself.
	newWorkdir := workdir
	if workdir != "" {
		if resolved, werr := d.resolveWorkdir(r.Context(), appID, userID, newSid, ""); werr == nil && resolved != "" && resolved != workdir && filepath.Clean(filepath.Dir(workdir)) == filepath.Clean(filepath.Dir(resolved)) {
			if cerr := copyDirTree(workdir, resolved); cerr != nil {
				d.logger.Warn("forkSession: workspace copy failed, fork will share the parent's workdir instead",
					"src", workdir, "dst", resolved, "err", cerr.Error())
			} else {
				newWorkdir = resolved
			}
		}
	}
	title := "Fork of " + forkLabel(srcTitle, srcSid)

	startMeta := sessionstore.MetaPayload{}
	for i := range jres.Events {
		if jres.Events[i].Type == sessionstore.EventSessionStarted && jres.Events[i].Meta != nil {
			startMeta = *jres.Events[i].Meta
			break
		}
	}
	startMeta.Title = title
	startMeta.Workspace = workspace
	startMeta.Workdir = newWorkdir
	startMeta.Interrupted = false

	evs := make([]sessionstore.Event, 0, len(jres.Events)+1)
	evs = append(evs, sessionstore.Event{
		Type:      sessionstore.EventSessionStarted,
		SessionID: newSid,
		AppID:     appID,
		UserID:    userID,
		Meta:      &startMeta,
	})
	var userMsgs, asstMsgs int
	for i := range jres.Events {
		e := jres.Events[i]
		if e.Type == sessionstore.EventSessionStarted {
			continue
		}
		if beforeSeq > 0 && e.Seq >= beforeSeq {
			continue
		}
		e.Seq = 0
		e.SessionID = newSid
		e.AppID = appID
		e.UserID = userID
		evs = append(evs, e)
		switch e.Type {
		case sessionstore.EventUserMessage:
			userMsgs++
		case sessionstore.EventAssistantMessage:
			asstMsgs++
		}
	}

	ctxApp, cancelApp := appendCtx(r.Context())
	defer cancelApp()
	if _, err := d.sessionStore.AppendDurableBatch(ctxApp, evs); err != nil {
		writeError(w, appendErrStatus(err), "append_failed", err.Error())
		return
	}
	if err := d.sessionStore.SyncMetaToDisk(newSid); err != nil {
		d.logger.Warn("forkSession: sync meta failed", "sid", newSid, "err", err.Error())
	}

	snap, _, _ := sessionstore.ReadSnapshot(d.sessionPaths.SessionDir(srcSid))
	partial := snap != nil && snap.CutoffSeq > 0

	writeJSON(w, http.StatusCreated, map[string]any{
		"session_id":        newSid,
		"source_session_id": srcSid,
		"forked_from":       srcSid,
		"new_session_id":    newSid,
		"forked":            true,
		"title":             title,
		"message_count":     userMsgs + asstMsgs,
		"events_copied":     len(evs) - 1,
		"partial_history":   partial,
		"instance_id":       d.envelopeBuilder.InstanceID,
	})
}

func (d *Daemon) exportSession(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	state, err := d.requireOwnedSession(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}

	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "markdown"
	}
	if format != "markdown" && format != "json" {
		writeError(w, http.StatusBadRequest, "bad_format", "unsupported format: use 'markdown' or 'json'")
		return
	}

	jres, err := sessionstore.ReadJSONL(d.sessionPaths.EventsFile(sid), sessionstore.JSONLBestEffort, "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "read_failed", err.Error())
		return
	}
	snap, _, _ := sessionstore.ReadSnapshot(d.sessionPaths.SessionDir(sid))
	visible := filterClientHidden(jres.Events)
	transcript := sessionstore.ClientMessages(sessionstore.TranscriptFromParts(snap, visible))
	isVisitor := false
	if e := embedUserOf(r.Context()); e != nil && e.valid() {
		isVisitor = true
		_, transcript = visitorView(visible, transcript)
	}

	state.RLock()
	appID := state.AppID
	title := state.Title
	workspace := state.Workspace
	firstSeq := state.FirstSeq
	lastSeq := state.LastSeq
	state.RUnlock()
	if isVisitor {
		workspace = ""
	}
	if d.appHidesWork(appID) {
		transcript = sanitizeMessagesWithoutWork(transcript, isVisitor)
	}
	if title == "" {
		title = "Untitled Session"
	}

	turns := 0
	for i := range transcript {
		if transcript[i].Role == "user" {
			turns++
		}
	}

	if format == "json" {
		writeJSON(w, http.StatusOK, map[string]any{
			"format":        "json",
			"session_id":    sid,
			"app_id":        appID,
			"title":         title,
			"workspace":     workspace,
			"first_seq":     firstSeq,
			"last_seq":      lastSeq,
			"turns":         turns,
			"message_count": len(transcript),
			"messages":      transcript,
			"instance_id":   d.envelopeBuilder.InstanceID,
		})
		return
	}

	md := renderTranscriptMarkdown(title, appID, sid, transcript, turns)
	writeJSON(w, http.StatusOK, map[string]any{
		"content":       md,
		"format":        "markdown",
		"filename":      fmt.Sprintf("%s_%s.md", sanitizeFilename(appID), shortSessionID(sid)),
		"turns":         turns,
		"message_count": len(transcript),
	})
}

func renderTranscriptMarkdown(title, appID, sid string, transcript []sessionstore.Message, turns int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", title)
	fmt.Fprintf(&b, "**App:** %s | **Session:** `%s`\n\n---\n\n", appID, shortSessionID(sid))

	turn := 0
	for i := range transcript {
		m := &transcript[i]
		content := strings.TrimSpace(m.Content)
		switch m.Role {
		case "user":
			turn++
			fmt.Fprintf(&b, "## Turn %d\n\n**User:**\n\n%s\n\n", turn, content)
		case "assistant":
			if content != "" {
				fmt.Fprintf(&b, "**Assistant:**\n\n%s\n\n", content)
			}
			for _, id := range m.ToolCallIDs {
				if id != "" {
					fmt.Fprintf(&b, "> 🔧 `%s`\n\n", id)
				}
			}
		case "tool":
			if content != "" {
				if len(content) > 500 {
					content = content[:500] + "\n… (truncated)"
				}
				fmt.Fprintf(&b, "> **Result:**\n>\n> %s\n\n", strings.ReplaceAll(content, "\n", "\n> "))
			}
		}
	}
	fmt.Fprintf(&b, "---\n\n*Exported · %d turns · %d messages*\n", turns, len(transcript))
	return b.String()
}

func forkLabel(title, sid string) string {
	if t := strings.TrimSpace(title); t != "" {
		return t
	}
	return shortSessionID(sid)
}

func shortSessionID(sid string) string {
	if len(sid) > 8 {
		return sid[:8]
	}
	return sid
}

func sanitizeFilename(s string) string {
	if s == "" {
		return "session"
	}
	repl := func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return '_'
		}
	}
	return strings.Map(repl, s)
}
