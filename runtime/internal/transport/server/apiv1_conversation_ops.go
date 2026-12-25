package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm/clause"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func (d *Daemon) v1PatchConversation(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok || v1RefuseRun(w, r, sid, "modify") {
		return
	}
	var req struct {
		Title           *string `json:"title"`
		Model           *string `json:"model"`
		ReasoningEffort *string `json:"reasoning_effort"`
	}
	if !v1Decode(w, r, &req) {
		return
	}
	if req.Title == nil && req.Model == nil && req.ReasoningEffort == nil {
		v1Invalid(w, r, "title", "provide title, model and/or reasoning_effort")
		return
	}
	if req.Title != nil {
		t := strings.TrimSpace(*req.Title)
		if t == "" || len(t) > v1MaxTitle {
			v1Invalid(w, r, "title", "1 to 200 characters")
			return
		}
		x := d.v1Call(r, http.MethodPatch, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+url.PathEscape(sid), nil, map[string]any{"title": t})
		if x.Status >= 300 {
			v1Relay(w, r, x)
			return
		}
	}
	if req.Model != nil || req.ReasoningEffort != nil {
		m := ""
		if req.Model != nil {
			m = strings.TrimSpace(*req.Model)
			if m != "" && !v1ModelRe.MatchString(m) {
				v1Invalid(w, r, "model", "a model id the gateway knows, such as anthropic/claude-haiku-5.5")
				return
			}
		} else if d.sessionStore != nil {
			if st, err := d.sessionStore.State(sid); err == nil && st != nil {
				snap := st.Snapshot()
				m = snap.ModelOverrides[snap.EntryAgent]
			}
		}
		effort := ""
		if req.ReasoningEffort != nil {
			effort = strings.TrimSpace(*req.ReasoningEffort)
			switch effort {
			case "", "none", "minimal", "low", "medium", "high", "xhigh":
			default:
				v1Invalid(w, r, "reasoning_effort", "none, minimal, low, medium, high or xhigh")
				return
			}
		} else if d.sessionStore != nil {
			if st, err := d.sessionStore.State(sid); err == nil && st != nil {
				effort = st.Snapshot().ReasoningEffort
			}
		}
		p := v1PrincipalOf(r.Context())
		if req.Model != nil && p.ClientToken && !d.v1ClientModelAllowed(r.Context(), agent, m) {
			v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "model_not_allowed", Message: "this model is not offered by this agent"})
			return
		}
		rawBody, _ := json.Marshal(map[string]any{"model": m, "reasoning_effort": effort})
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("app_id", agent)
		rctx.URLParams.Add("session_id", sid)
		mctx := context.WithValue(withUserID(r.Context(), v1Caller(p)), chi.RouteCtxKey, rctx)
		mreq := httptest.NewRequest(http.MethodPut, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+url.PathEscape(sid)+"/model", bytes.NewReader(rawBody)).WithContext(mctx)
		mrec := httptest.NewRecorder()
		d.putSessionModel(mrec, mreq)
		if mrec.Code >= 300 {
			v1Relay(w, r, v1Reply{Status: mrec.Code, Body: mrec.Body.Bytes()})
			return
		}
	}
	v1OK(w, http.StatusOK, d.v1ConversationViewFor(r, sid, agent))
}

func (d *Daemon) v1ClientModelAllowed(ctx context.Context, agent, model string) bool {
	if model == "" {
		return true
	}
	if d.appMgr == nil {
		return false
	}
	def, err := d.appMgr.GetManifest(ctx, agent)
	if err != nil || def == nil {
		return false
	}
	_, brain := resolveEntryAgent(def, "")
	if brain == nil {
		return false
	}
	return model == brain.Model || slices.Contains(brain.Models, model)
}

func (d *Daemon) v1ListQueue(w http.ResponseWriter, r *http.Request) {
	sid, _, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	st, err := d.sessionStore.State(sid)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "conversation_not_found", Message: "no conversation with this id for this key"})
		return
	}
	st.RLock()
	rows := append([]sessionstore.QueueEntry(nil), st.Queue...)
	st.RUnlock()
	items := v1QueueOf(rows)
	v1OK(w, http.StatusOK, map[string]any{"data": nonNil(items), "next_cursor": nil})
}

func (d *Daemon) v1DeleteQueueEntry(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	entry := chi.URLParam(r, "entry")
	if entry == "" || len(entry) > 128 {
		v1Invalid(w, r, "entry", "a queue entry id")
		return
	}
	x := d.v1Call(r, http.MethodDelete, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+url.PathEscape(sid)+"/queue/"+url.PathEscape(entry), nil, nil)
	if x.Status >= 300 {
		v1Relay(w, r, x)
		return
	}
	v1OK(w, http.StatusOK, map[string]any{"id": entry, "deleted": true})
}

func (d *Daemon) v1CompactConversation(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok || v1RefuseRun(w, r, sid, "compact") {
		return
	}
	if requestHasBody(r) {
		var empty struct{}
		if !v1Decode(w, r, &empty) {
			return
		}
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Minute))
	x := d.v1Call(r, http.MethodPost, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+url.PathEscape(sid)+"/compact", nil, map[string]any{})
	if x.Status >= 300 {
		v1Relay(w, r, x)
		return
	}
	var body map[string]any
	_ = x.decode(&body)
	out := d.v1ConversationViewFor(r, sid, agent)
	if compacted, has := body["context_compacted"]; has {
		out["compacted"] = compacted
	}
	v1OK(w, http.StatusOK, out)
}

func (d *Daemon) v1ForkConversation(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok || v1RefuseRun(w, r, sid, "fork") {
		return
	}
	var req struct {
		BeforeSeq uint64 `json:"before_seq"`
		Title     string `json:"title"`
	}
	if requestHasBody(r) && !v1Decode(w, r, &req) {
		return
	}
	if len(req.Title) > v1MaxTitle {
		v1Invalid(w, r, "title", "at most 200 characters")
		return
	}
	q := url.Values{}
	if req.BeforeSeq > 0 {
		q.Set("before_seq", strconv.FormatUint(req.BeforeSeq, 10))
	}
	x := d.v1Call(r, http.MethodPost, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+url.PathEscape(sid)+"/fork", q, map[string]any{})
	if x.Status >= 300 {
		v1Relay(w, r, x)
		return
	}
	var forked struct {
		NewSessionID string `json:"new_session_id"`
		SessionID    string `json:"session_id"`
	}
	if err := x.decode(&forked); err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	newID := forked.NewSessionID
	if newID == "" {
		newID = forked.SessionID
	}
	if newID == "" {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	if title := strings.TrimSpace(req.Title); title != "" {
		_ = d.v1Call(r, http.MethodPatch, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+newID, nil, map[string]any{"title": title})
	}
	out := d.v1ConversationViewFor(r, newID, agent)
	out["forked_from"] = v1PublicID(sid)
	v1OK(w, http.StatusCreated, out)
}

func (d *Daemon) v1ExportConversation(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "markdown"
	}
	if format == "events" {
		d.v1ExportEvents(w, r, sid)
		return
	}
	if format != "markdown" && format != "json" {
		v1Invalid(w, r, "format", "markdown, json or events")
		return
	}
	x := d.v1Call(r, http.MethodGet, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+url.PathEscape(sid)+"/export", url.Values{"format": {format}}, nil)
	if x.Status >= 300 {
		v1Relay(w, r, x)
		return
	}
	var body map[string]any
	if err := x.decode(&body); err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	delete(body, "instance_id")
	delete(body, "workspace")
	body["id"] = v1PublicID(sid)
	body["agent"] = agent
	delete(body, "session_id")
	delete(body, "app_id")
	v1OKCompressed(w, r, http.StatusOK, body)
}

func (d *Daemon) v1ListTasks(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	if d.appHidesWork(agent) {
		v1OK(w, http.StatusOK, map[string]any{"data": []any{}, "next_cursor": nil})
		return
	}
	st, err := d.sessionStore.State(sid)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "conversation_not_found", Message: "no conversation with this id for this key"})
		return
	}
	snap := st.Snapshot()
	items := make([]map[string]any, 0, len(snap.BackgroundTasks))
	for _, tk := range snap.BackgroundTasks {
		row := map[string]any{
			"id":     tk.TaskID,
			"status": tk.State,
		}
		if tk.Tool != "" {
			row["tool"] = tk.Tool
		}
		if tk.Label != "" {
			row["label"] = tk.Label
		}
		if tk.Error != "" {
			row["error"] = tk.Error
		}
		if tk.ElapsedMs > 0 {
			row["duration_ms"] = tk.ElapsedMs
		}
		items = append(items, row)
	}
	v1OK(w, http.StatusOK, map[string]any{"data": items, "next_cursor": nil})
}

func (d *Daemon) v1CancelTask(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	taskID := chi.URLParam(r, "task")
	if taskID == "" || len(taskID) > 128 {
		v1Invalid(w, r, "task", "a task id")
		return
	}
	x := d.v1Call(r, http.MethodPost, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+url.PathEscape(sid)+"/tasks/"+url.PathEscape(taskID)+"/cancel", nil, map[string]any{})
	if x.Status >= 300 {
		v1Relay(w, r, x)
		return
	}
	v1OK(w, http.StatusOK, map[string]any{"id": taskID, "cancelled": true})
}

func (d *Daemon) v1ConversationMemory(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	if d.appHidesWork(agent) {
		v1OK(w, http.StatusOK, map[string]any{"entries": map[string]string{}, "facts": []string{}, "goal": "", "todos": []any{}})
		return
	}
	st, err := d.sessionStore.State(sid)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "conversation_not_found", Message: "no conversation with this id for this key"})
		return
	}
	snap := st.Snapshot()
	entries := make(map[string]string, len(snap.Memory))
	for k, v := range snap.Memory {
		entries[k] = v
	}
	v1OK(w, http.StatusOK, map[string]any{
		"entries": entries,
		"facts":   nonNil(snap.Facts),
		"goal":    snap.Goal,
		"todos":   nonNil(v1TodosOf(snap.Todos)),
	})
}

func (d *Daemon) v1PostFeedback(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	var req struct {
		MessageID string `json:"message_id"`
		Rating    string `json:"rating"`
	}
	if !v1Decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.MessageID) == "" || len(req.MessageID) > 64 {
		v1Invalid(w, r, "message_id", "1 to 64 characters")
		return
	}
	if req.Rating != "up" && req.Rating != "down" && req.Rating != "none" {
		v1Invalid(w, r, "rating", "up, down or none")
		return
	}
	db := d.DB()
	if db == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "feedback store is not available"})
		return
	}
	caller := v1Caller(v1PrincipalOf(r.Context()))
	if req.Rating == "none" {
		if err := db.WithContext(r.Context()).Where("user_id = ? AND session_id = ? AND message_id = ?", caller, sid, req.MessageID).Delete(&models.MessageFeedback{}).Error; err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
			return
		}
	} else {
		fb := models.MessageFeedback{
			UserID:    caller,
			SessionID: sid,
			MessageID: req.MessageID,
			AppID:     agent,
			Rating:    req.Rating,
			UpdatedAt: time.Now(),
		}
		if err := db.WithContext(r.Context()).Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "user_id"}, {Name: "session_id"}, {Name: "message_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"rating", "app_id", "updated_at"}),
		}).Create(&fb).Error; err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
			return
		}
	}
	v1OK(w, http.StatusOK, map[string]any{"message_id": req.MessageID, "rating": req.Rating})
}

func (d *Daemon) v1GetPins(w http.ResponseWriter, r *http.Request) {
	sid, _, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	db := d.DB()
	if db == nil {
		v1OK(w, http.StatusOK, map[string]any{"data": []pinView{}, "next_cursor": nil})
		return
	}
	caller := v1Caller(v1PrincipalOf(r.Context()))
	var rows []models.MessagePin
	if err := db.WithContext(r.Context()).Where("user_id = ? AND session_id = ?", caller, sid).Order("created_at DESC").Find(&rows).Error; err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	out := make([]pinView, 0, len(rows))
	for i := range rows {
		out = append(out, pinView{
			MessageID: rows[i].MessageID,
			Text:      rows[i].Text,
			Author:    rows[i].Author,
			MessageTs: rows[i].MessageTs,
			PinnedAt:  rows[i].CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	v1OK(w, http.StatusOK, map[string]any{"data": out, "next_cursor": nil})
}

func (d *Daemon) v1PostPin(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	var req struct {
		MessageID string `json:"message_id"`
		Pinned    bool   `json:"pinned"`
		Text      string `json:"text"`
		Author    string `json:"author"`
		MessageTs string `json:"message_ts"`
	}
	if !v1Decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.MessageID) == "" || len(req.MessageID) > 64 {
		v1Invalid(w, r, "message_id", "1 to 64 characters")
		return
	}
	db := d.DB()
	if db == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "pin store is not available"})
		return
	}
	caller := v1Caller(v1PrincipalOf(r.Context()))
	if req.Pinned {
		pin := models.MessagePin{
			UserID:    caller,
			SessionID: sid,
			MessageID: req.MessageID,
			AppID:     agent,
			Author:    truncateRunes(req.Author, 128),
			Text:      truncateRunes(req.Text, maxPinTextRunes),
			MessageTs: truncateRunes(req.MessageTs, 64),
			CreatedAt: time.Now(),
		}
		if err := db.WithContext(r.Context()).Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "user_id"}, {Name: "session_id"}, {Name: "message_id"}},
			DoNothing: true,
		}).Create(&pin).Error; err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
			return
		}
	} else {
		if err := db.WithContext(r.Context()).Where("user_id = ? AND session_id = ? AND message_id = ?", caller, sid, req.MessageID).Delete(&models.MessagePin{}).Error; err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
			return
		}
	}
	v1OK(w, http.StatusOK, map[string]any{"message_id": req.MessageID, "pinned": req.Pinned})
}

func (d *Daemon) v1OpenVoice(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok || v1RefuseRun(w, r, sid, "open voice on") {
		return
	}
	var body map[string]any
	if requestHasBody(r) && !v1Decode(w, r, &body) {
		return
	}
	if body == nil {
		body = map[string]any{}
	}
	x := d.v1Call(r, http.MethodPost, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+url.PathEscape(sid)+"/voice/room", nil, body)
	if x.Status >= 300 {
		v1Relay(w, r, x)
		return
	}
	var out map[string]any
	if err := x.decode(&out); err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	v1OK(w, http.StatusOK, out)
}

func (d *Daemon) v1GetFile(w http.ResponseWriter, r *http.Request) {
	if !v1NeedUser(w, r) {
		return
	}
	hash := chi.URLParam(r, "hash")
	if !isHexHash(hash) {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "file_not_found", Message: "no file with this hash in this conversation"})
		return
	}
	if grant := r.URL.Query().Get("grant"); grant != "" {
		p := v1PrincipalOf(r.Context())
		if d.blobStore == nil || p.Kind != v1Project || !d.fileGranted(grant, p.Project.ID, hash, time.Now()) {
			v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "file_not_found", Message: "this grant does not open this file, or it has ended"})
			return
		}
		d.v1ServeFile(w, r, sessionstore.BlobRef{Hash: hash})
		return
	}
	convParam := strings.TrimSpace(r.URL.Query().Get("conversation"))
	if convParam == "" {
		v1Invalid(w, r, "conversation", "name the conversation that holds this attachment")
		return
	}
	sid, ok := v1InternalID(convParam)
	notFound := v1Problem{Status: http.StatusNotFound, Code: "file_not_found", Message: "no file with this hash in this conversation"}
	if !ok || d.sessionStore == nil || d.blobStore == nil {
		v1Fail(w, r, notFound)
		return
	}
	owner, app, err := d.sessionOwnerApp(sid)
	p := v1PrincipalOf(r.Context())
	if err != nil || owner == "" || owner != v1Caller(p) || (p.Kind == v1Project && !v1ProjectHas(p, app)) || !v1AgentAllowed(r, app) {
		v1Fail(w, r, notFound)
		return
	}
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		v1Fail(w, r, notFound)
		return
	}
	snap := st.Snapshot()
	var matched *sessionstore.BlobRef
	for i := range snap.Messages {
		for j := range snap.Messages[i].Attachments {
			if snap.Messages[i].Attachments[j].Hash == hash {
				b := snap.Messages[i].Attachments[j]
				matched = &b
				break
			}
		}
		if matched != nil {
			break
		}
	}
	for _, c := range snap.ToolCalls {
		for i := range c.Files {
			if matched == nil && c.Files[i].Hash == hash {
				matched = &c.Files[i]
			}
		}
	}
	if matched == nil {
		v1Fail(w, r, notFound)
		return
	}
	d.v1ServeFile(w, r, *matched)
}

func (d *Daemon) v1ServeFile(w http.ResponseWriter, r *http.Request, f sessionstore.BlobRef) {
	rc, err := d.blobStore.Get(r.Context(), f.Hash)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "file_not_found", Message: "this file is no longer kept"})
		return
	}
	defer rc.Close()
	ct := f.Mime
	if ct == "" {
		ct = "application/octet-stream"
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	if f.Name != "" {
		h.Set("Content-Disposition", "attachment; filename=\""+strings.ReplaceAll(v1FileName(f.Name), "\"", "")+"\"")
	} else {
		h.Set("Content-Disposition", "attachment")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
}

func (d *Daemon) v1TranscribeAudio(w http.ResponseWriter, r *http.Request) {
	if !v1NeedUser(w, r) {
		return
	}
	if d.llmClient == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "transcription_unavailable", Message: "audio transcription is not available on this server"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, transcribeMaxBytes)
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	var (
		audio    []byte
		filename string
		mimeType string
		lang     string
		agentID  string
	)
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(transcribeMaxBytes); err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusRequestEntityTooLarge, Code: "invalid_multipart", Message: "invalid or oversized multipart audio upload (max 25 MB)"})
			return
		}
		var (
			file   multipart.File
			header *multipart.FileHeader
			err    error
		)
		file, header, err = r.FormFile("audio")
		if err != nil {
			file, header, err = r.FormFile("file")
		}
		if err != nil {
			v1Invalid(w, r, "file", "multipart form field file or audio is required")
			return
		}
		defer file.Close()
		data, rerr := io.ReadAll(file)
		if rerr != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusRequestEntityTooLarge, Code: "audio_too_large", Message: "audio exceeds 25 MB"})
			return
		}
		audio = data
		filename = header.Filename
		mimeType = header.Header.Get("Content-Type")
		lang = strings.TrimSpace(r.FormValue("language"))
		agentID = strings.TrimSpace(r.FormValue("agent"))
	} else {
		if !v1RawAudioType(ct) {
			v1Fail(w, r, v1Problem{Status: http.StatusUnsupportedMediaType, Code: "unsupported_media_type", Message: "send the audio as the multipart field file, or as raw bytes with an audio Content-Type such as audio/webm", Fields: map[string]string{"Content-Type": "multipart/form-data, audio/*, video/* or application/octet-stream"}})
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusRequestEntityTooLarge, Code: "audio_too_large", Message: "audio exceeds 25 MB"})
			return
		}
		audio = data
		filename = r.URL.Query().Get("name")
		mimeType = ct
		lang = strings.TrimSpace(r.URL.Query().Get("language"))
		agentID = strings.TrimSpace(r.URL.Query().Get("agent"))
	}
	if len(bytes.TrimSpace(audio)) == 0 {
		v1Invalid(w, r, "file", "audio payload is empty")
		return
	}
	if i := strings.IndexByte(lang, '-'); i > 0 {
		lang = lang[:i]
	}
	if agentID != "" {
		p := v1PrincipalOf(r.Context())
		if !v1AgentRe.MatchString(agentID) || !v1AgentAllowed(r, agentID) || (p != nil && p.Kind == v1Project && !v1ProjectHas(p, agentID)) {
			v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "agent_not_found", Message: "no agent with this id for this key"})
			return
		}
	}
	model := "whisper-1"
	if d.cfg != nil && d.cfg.Voice.STTModel != "" {
		model = d.cfg.Voice.STTModel
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(70 * time.Second))
	text, err := d.llmClient.TranscribeText(r.Context(), &llm.TranscribeRequest{
		Model:    model,
		Audio:    audio,
		Format:   uploadAudioFormat(filename, mimeType),
		Language: lang,
		UserJWT:  d.resolveGatewayJWT(r),
		AppID:    agentID,
		UserID:   v1Caller(v1PrincipalOf(r.Context())),
		Timeout:  60 * time.Second,
	})
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusBadGateway, Code: "transcription_failed", Message: "The audio could not be transcribed. Retry later.", Retryable: true})
		return
	}
	out := map[string]any{"text": strings.TrimSpace(text)}
	if lang != "" {
		out["language"] = lang
	}
	v1OK(w, http.StatusOK, out)
}

func v1RawAudioType(ct string) bool {
	base, _, _ := strings.Cut(ct, ";")
	base = strings.TrimSpace(base)
	switch {
	case base == "", base == "application/octet-stream", base == "application/ogg":
		return true
	case strings.HasPrefix(base, "audio/"), strings.HasPrefix(base, "video/"):
		return true
	}
	return false
}

var _ = json.Marshal
