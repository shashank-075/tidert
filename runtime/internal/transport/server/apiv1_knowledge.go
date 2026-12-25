package server

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
)

const (
	v1ScopeKnowledgeRead  = "knowledge:read"
	v1ScopeKnowledgeWrite = "knowledge:write"
)

func (d *Daemon) mountAPIv1Knowledge(r chi.Router) {
	r.Get("/knowledge", d.v1ListKnowledge)
	r.Post("/knowledge/{kb}/search", d.v1SearchKnowledge)
	r.Get("/knowledge/{kb}/documents", d.v1ListKnowledgeDocuments)
	r.Post("/knowledge/{kb}/documents", d.v1AddKnowledgeDocument)
	r.Delete("/knowledge/{kb}/documents/{document}", d.v1DeleteKnowledgeDocument)
}

func (d *Daemon) v1ListKnowledge(w http.ResponseWriter, r *http.Request) {
	if !d.v1Allow(w, r, v1ScopeKnowledgeRead) {
		return
	}
	x := d.v1Call(r, http.MethodGet, "/api/kb", nil, nil)
	if x.Status != http.StatusOK {
		v1Relay(w, r, x)
		return
	}
	var body struct {
		Bases []map[string]any `json:"knowledge_bases"`
	}
	if x.decode(&body) != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusBadGateway, Code: "knowledge_failed", Message: "The knowledge bases could not be read. Retry later."})
		return
	}
	out := make([]map[string]any, 0, len(body.Bases))
	for _, b := range body.Bases {
		out = append(out, map[string]any{"id": b["id"], "name": b["name"], "created_at": b["created_at"]})
	}
	v1OK(w, http.StatusOK, map[string]any{"data": out, "knowledge": out, "next_cursor": nil})
}

func (d *Daemon) v1SearchKnowledge(w http.ResponseWriter, r *http.Request) {
	if !d.v1Allow(w, r, v1ScopeKnowledgeRead) {
		return
	}
	var in struct {
		Query string `json:"query"`
		TopK  int    `json:"top_k"`
	}
	if !v1Decode(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Query) == "" || len(in.Query) > 2000 {
		v1Invalid(w, r, "query", "1 to 2000 characters")
		return
	}
	if in.TopK < 0 || in.TopK > 20 {
		v1Invalid(w, r, "top_k", "1 to 20, or 0 for 8")
		return
	}
	if in.TopK == 0 {
		in.TopK = 8
	}
	kb := chi.URLParam(r, "kb")
	x := d.v1Call(r, http.MethodPost, "/api/kb/"+url.PathEscape(kb)+"/query", nil, map[string]any{"query": in.Query, "top_k": in.TopK})
	if x.Status != http.StatusOK {
		v1Relay(w, r, x)
		return
	}
	var out struct {
		Hits []map[string]any `json:"hits"`
	}
	if x.decode(&out) != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusBadGateway, Code: "knowledge_failed", Message: "The search could not finish. Retry later."})
		return
	}
	hits := nonNil(out.Hits)
	v1OK(w, http.StatusOK, map[string]any{"data": hits, "hits": hits})
}

func (d *Daemon) v1ListKnowledgeDocuments(w http.ResponseWriter, r *http.Request) {
	if !d.v1Allow(w, r, v1ScopeKnowledgeRead) {
		return
	}
	kb := chi.URLParam(r, "kb")
	x := d.v1Call(r, http.MethodGet, "/api/kb/"+url.PathEscape(kb)+"/documents", nil, nil)
	if x.Status != http.StatusOK {
		v1Relay(w, r, x)
		return
	}
	var body struct {
		Documents []map[string]any `json:"documents"`
	}
	if x.decode(&body) != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusBadGateway, Code: "knowledge_failed", Message: "The documents could not be read. Retry later."})
		return
	}
	docs := nonNil(body.Documents)
	v1OK(w, http.StatusOK, map[string]any{"data": docs, "next_cursor": nil})
}

func (d *Daemon) v1AddKnowledgeDocument(w http.ResponseWriter, r *http.Request) {
	if !d.v1Allow(w, r, v1ScopeKnowledgeWrite) {
		return
	}
	var req struct {
		FileHash string `json:"file_hash"`
		Name     string `json:"name"`
		URL      string `json:"url"`
		Folder   string `json:"folder"`
	}
	if !v1Decode(w, r, &req) {
		return
	}
	kb := chi.URLParam(r, "kb")
	if strings.TrimSpace(req.URL) != "" && strings.TrimSpace(req.FileHash) != "" {
		v1Invalid(w, r, "url", "provide either file_hash or url, not both")
		return
	}
	if strings.TrimSpace(req.URL) != "" {
		x := d.v1Call(r, http.MethodPost, "/api/kb/"+url.PathEscape(kb)+"/website", nil, map[string]any{"url": strings.TrimSpace(req.URL), "folder": req.Folder})
		if x.Status >= 300 {
			v1Relay(w, r, x)
			return
		}
		var out map[string]any
		_ = x.decode(&out)
		v1OK(w, http.StatusCreated, out)
		return
	}
	if !isHexHash(req.FileHash) {
		v1Invalid(w, r, "file_hash", "the hash returned by POST /v1/files, or provide url")
		return
	}
	name := v1FileName(req.Name)
	if name == "" {
		v1Invalid(w, r, "name", "filename with extension is required when indexing file_hash")
		return
	}
	if d.blobStore == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "files_unavailable", Message: "file storage is not available"})
		return
	}
	if !d.v1UploadAllowed(r.Context(), req.FileHash, v1UploadOwners(v1PrincipalOf(r.Context()))...) {
		v1Invalid(w, r, "file_hash", "no file with hash "+req.FileHash+": upload it with POST /v1/files first")
		return
	}
	rc, err := d.blobStore.Get(r.Context(), req.FileHash)
	if err != nil {
		v1Invalid(w, r, "file_hash", "no file with hash "+req.FileHash+": upload it with POST /v1/files first")
		return
	}
	defer rc.Close()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", name)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	if _, err := io.Copy(fw, io.LimitReader(rc, kbUploadMaxBytes+1)); err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	if req.Folder != "" {
		_ = mw.WriteField("folder", req.Folder)
	}
	_ = mw.Close()

	target := "/api/kb/" + url.PathEscape(kb) + "/documents"
	ctx := context.WithValue(r.Context(), chi.RouteCtxKey, (*chi.Context)(nil))
	innerReq, err := http.NewRequestWithContext(ctx, http.MethodPost, target, &buf)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	innerReq.RemoteAddr = r.RemoteAddr
	innerReq.Host = r.Host
	innerReq.Header.Set("Authorization", "Bearer "+v1PrincipalOf(r.Context()).bearer)
	innerReq.Header.Set("Content-Type", mw.FormDataContentType())
	innerReq.Header.Set("X-Request-Id", v1TraceOf(r.Context()))
	rec := httptest.NewRecorder()
	d.v1Router().ServeHTTP(rec, innerReq)
	reply := v1Reply{Status: rec.Code, Body: rec.Body.Bytes()}
	if reply.Status >= 300 {
		v1Relay(w, r, reply)
		return
	}
	var out map[string]any
	_ = reply.decode(&out)
	v1OK(w, http.StatusCreated, out)
}

func (d *Daemon) v1DeleteKnowledgeDocument(w http.ResponseWriter, r *http.Request) {
	if !d.v1Allow(w, r, v1ScopeKnowledgeWrite) {
		return
	}
	kb := chi.URLParam(r, "kb")
	doc := chi.URLParam(r, "document")
	x := d.v1Call(r, http.MethodDelete, "/api/kb/"+url.PathEscape(kb)+"/documents/"+url.PathEscape(doc), nil, nil)
	if x.Status >= 300 {
		v1Relay(w, r, x)
		return
	}
	v1OK(w, http.StatusOK, map[string]any{"id": doc, "deleted": true})
}
