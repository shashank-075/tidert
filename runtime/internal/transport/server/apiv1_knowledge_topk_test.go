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

func TestV1_KnowledgeSearchRefusesATopKItWouldNotHonour(t *testing.T) {
	d := &Daemon{}
	for _, topK := range []string{"50", "21", "-1"} {
		req := httptest.NewRequest(http.MethodPost, "/v1/knowledge/kb1/search", strings.NewReader(`{"query":"refund","top_k":`+topK+`}`))
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("kb", "kb1")
		ctx := context.WithValue(req.Context(), v1PrincipalKey, &v1Principal{Kind: v1Account, Account: "alice"})
		req = req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx))
		rec := httptest.NewRecorder()
		func() {
			defer func() { _ = recover() }()
			d.v1SearchKnowledge(rec, req)
		}()
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		e, _ := out["error"].(map[string]any)
		f, _ := e["fields"].(map[string]any)
		if rec.Code != http.StatusUnprocessableEntity || f["top_k"] == nil {
			t.Fatalf("top_k %s was not refused: %d %s", topK, rec.Code, rec.Body.String())
		}
	}
}
