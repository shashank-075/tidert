package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

var v1RunRefused = map[string]bool{
	"PATCH /v1/conversations/{conversation}":             true,
	"DELETE /v1/conversations/{conversation}":            true,
	"PUT /v1/conversations/{conversation}/files/content": true,
	"POST /v1/conversations/{conversation}/files/ops":    true,
	"POST /v1/conversations/{conversation}/files/review": true,
	"POST /v1/conversations/{conversation}/fork":         true,
	"POST /v1/conversations/{conversation}/compact":      true,
	"POST /v1/conversations/{conversation}/voice":        true,
}

func TestV1Subagents_EveryConversationRouteTreatsARunLikeItsParent(t *testing.T) {
	f := newV1RunFixture(t)
	child := v1PublicID(f.child)
	var reached []string
	inner := chi.NewRouter()
	record := func(w http.ResponseWriter, r *http.Request) {
		reached = append(reached, sessionIDParam(r))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}
	inner.HandleFunc("/api/apps/{app}/sessions/{session_id}", record)
	inner.HandleFunc("/api/apps/{app}/sessions/{session_id}/*", record)
	f.x.d.v1Handler = inner
	call := func(method, path string) (int, string) {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		body := ""
		if method != http.MethodGet && method != http.MethodDelete {
			body = "{}"
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range f.owner {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		f.x.api.ServeHTTP(rec, req)
		var out struct {
			Error struct{ Code string } `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out.Error.Code
	}
	seen := 0
	_ = chi.Walk(f.x.api.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.Contains(route, "{conversation}") {
			return nil
		}
		seen++
		key := method + " " + route
		if key == "POST /v1/conversations/{conversation}/messages" {
			return nil
		}
		at := func(id string) string {
			p := strings.Replace(route, "{conversation}", id, 1)
			for _, k := range []string{"{approval}", "{entry}", "{task}"} {
				p = strings.ReplaceAll(p, k, "x1")
			}
			return p
		}
		reached = nil
		rootStatus, _ := call(method, at(f.root))
		rootReached := append([]string(nil), reached...)
		reached = nil
		runStatus, runCode := call(method, at(child))
		if v1RunRefused[key] {
			if runStatus != http.StatusConflict || runCode != "subagent_conversation" {
				t.Errorf("%s on a run: %d %s, want 409 subagent_conversation", key, runStatus, runCode)
			}
			return nil
		}
		if runCode == "subagent_conversation" {
			t.Errorf("%s refuses a run but is not in v1RunRefused: decide, then document it", key)
		}
		if runStatus != rootStatus {
			t.Errorf("%s: %d on the conversation, %d on its run", key, rootStatus, runStatus)
		}
		if key == "POST /v1/conversations/{conversation}/cancel" {
			return nil
		}
		if len(reached) != len(rootReached) || (len(reached) > 0 && reached[0] != f.child) {
			t.Errorf("%s on a run reached the engine for %q, want %q", key, reached, f.child)
		}
		return nil
	})
	if seen < 30 {
		t.Fatalf("only %d conversation routes found", seen)
	}
}
