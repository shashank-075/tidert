package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestV1Plans_AreWrittenListedAndDeleted(t *testing.T) {
	x := newV1Harness(t)
	_, sk, _ := x.project(t, `{"enabled":true}`)
	server := map[string]string{"Authorization": "Bearer " + sk}

	rec, out := x.do(t, "PUT", "/v1/plans/free", server, `{"name":"Free","limits":[{"counter":"messages","amount":5,"period":"day"}]}`)
	if rec.Code != http.StatusOK || out["key"] != "free" || out["is_default"] != true {
		t.Fatalf("the first plan is the default: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "PUT", "/v1/plans/pro", server, `{"name":"Pro","features":{"voice":true}}`)
	if rec.Code != http.StatusOK || out["is_default"] != false {
		t.Fatalf("another plan: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "GET", "/v1/plans", server, "")
	if data, _ := out["data"].([]any); rec.Code != http.StatusOK || len(data) != 2 {
		t.Fatalf("list: %d %v", rec.Code, out)
	}
	if rec, out = x.do(t, "DELETE", "/v1/plans/free", server, ""); rec.Code != http.StatusConflict || errCodeOf(out) != "default_plan" {
		t.Fatalf("the default plan cannot go: %d %v", rec.Code, out)
	}
	if rec, out = x.do(t, "DELETE", "/v1/plans/pro", server, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %v", rec.Code, out)
	}
}

func TestV1Knowledge_RoutesAnswerWhatTheSpecSays(t *testing.T) {
	d := &Daemon{}
	inner := chi.NewRouter()
	inner.Get("/api/kb", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"knowledge_bases": []map[string]any{{"id": "kb1", "name": "Support", "created_at": "2026-12-01T10:00:00Z", "documents": 3}}})
	})
	inner.Get("/api/kb/kb1/documents", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"documents": []kbDocView{{ID: "doc1", Name: "warranty.pdf", SourceType: "file", Status: "ready", Chunks: 4, Bytes: 2048, CreatedAt: "2026-12-01T10:00:00Z"}}})
	})
	inner.Post("/api/kb/kb1/website", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, kbDocView{ID: "doc2", Name: "example.com", SourceType: "website", URL: "https://example.com", Status: "indexing", CreatedAt: "2026-12-02T10:00:00Z"})
	})
	inner.Post("/api/kb/kb1/query", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"hits": []map[string]any{{"text": "Two years.", "source": "warranty.pdf", "chunk": 0, "score": 0.91}}})
	})
	inner.Delete("/api/kb/kb1/documents/doc1", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
	})
	d.v1Handler = inner
	api := chi.NewRouter()
	api.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), v1PrincipalKey, &v1Principal{Kind: v1Account, Account: "alice", bearer: "dk_test"})))
		})
	})
	api.Route("/v1", d.mountAPIv1Knowledge)
	do := func(method, path, body string) (int, map[string]any) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		v1RecordSample(t, method, path, rec.Code, rec.Header().Get("Content-Type"), []byte(body), rec.Body.Bytes())
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	if code, out := do("GET", "/v1/knowledge", ""); code != http.StatusOK || len(out["data"].([]any)) != 1 {
		t.Fatalf("list: %d %v", code, out)
	}
	if code, out := do("GET", "/v1/knowledge/kb1/documents", ""); code != http.StatusOK || len(out["data"].([]any)) != 1 {
		t.Fatalf("documents: %d %v", code, out)
	}
	if code, out := do("POST", "/v1/knowledge/kb1/documents", `{"url":"https://example.com"}`); code != http.StatusCreated || out["status"] != "indexing" {
		t.Fatalf("add a website: %d %v", code, out)
	}
	if code, out := do("POST", "/v1/knowledge/kb1/search", `{"query":"warranty","top_k":3}`); code != http.StatusOK || len(out["hits"].([]any)) != 1 {
		t.Fatalf("search: %d %v", code, out)
	}
	if code, out := do("DELETE", "/v1/knowledge/kb1/documents/doc1", ""); code != http.StatusOK || out["deleted"] != true {
		t.Fatalf("delete: %d %v", code, out)
	}
}
