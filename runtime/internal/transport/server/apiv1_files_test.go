package server

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/core/servicebus"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/modules/workspace"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func TestV1Conversations_AnAgentThatFailsIsReportedAsFailedNotCompleted(t *testing.T) {
	_, bus, _, _, cleanup := setupBridge(t)
	defer cleanup()
	d := signingTestDaemon()
	d.sessionStore = bus
	d.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	appendEv := func(ev sessionstore.Event) uint64 {
		seq, err := bus.AppendDurable(ctx, ev)
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	start := func(sid string) {
		appendEv(sessionstore.Event{Type: sessionstore.EventSessionStarted, SessionID: sid, AppID: "support", UserID: "ada", Meta: &sessionstore.MetaPayload{Workdir: t.TempDir()}})
	}
	start("conv-fails-1")
	asked := appendEv(sessionstore.Event{Type: sessionstore.EventUserMessage, SessionID: "conv-fails-1", AppID: "support", UserID: "ada", Message: &sessionstore.MessagePayload{Role: "user", Content: "fais le point"}})
	retry := true
	appendEv(sessionstore.Event{Type: sessionstore.EventError, SessionID: "conv-fails-1", AppID: "support", UserID: "ada",
		Error: &sessionstore.ErrorPayload{Code: "rate_limited", Message: "Le modèle est très demandé, réessayez dans une minute.", Retry: &retry, Source: "turn"}})
	start("conv-works-1")
	ok := appendEv(sessionstore.Event{Type: sessionstore.EventUserMessage, SessionID: "conv-works-1", AppID: "support", UserID: "ada", Message: &sessionstore.MessagePayload{Role: "user", Content: "bonjour"}})
	appendEv(sessionstore.Event{Type: sessionstore.EventError, SessionID: "conv-works-1", AppID: "support", UserID: "ada",
		Error: &sessionstore.ErrorPayload{Code: "timeout", Message: "old", Source: "turn"}})
	appendEv(sessionstore.Event{Type: sessionstore.EventAssistantMessage, SessionID: "conv-works-1", AppID: "support", UserID: "ada", Message: &sessionstore.MessagePayload{Role: "assistant", Content: "Bonjour !"}})

	req := httptest.NewRequest("GET", "/", nil)
	out := d.v1Await(req, "conv-fails-1", asked, "", 10)
	failure, _ := out["error"].(map[string]any)
	if out["status"] != "failed" || failure["code"] != "rate_limited" || failure["retryable"] != true || !strings.Contains(failure["message"].(string), "réessayez") {
		t.Fatalf("a failed agent was not reported as failed: %v", out)
	}
	if view := d.v1ConversationView("conv-fails-1", "support"); view["status"] != "failed" || view["last_error"] == nil {
		t.Fatalf("the conversation does not show its failure: %v", view)
	}
	out = d.v1Await(req, "conv-works-1", ok, "", 10)
	if out["status"] != "completed" || out["reply"] != "Bonjour !" || out["error"] != nil {
		t.Fatalf("an error followed by a reply must read as completed: %v", out)
	}
}

func TestV1Conversations_ATurnEndedByAToolSaysSo(t *testing.T) {
	_, bus, _, _, cleanup := setupBridge(t)
	defer cleanup()
	d := signingTestDaemon()
	d.sessionStore = bus
	d.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	for name, c := range map[string]struct {
		ends  bool
		after string
		want  any
	}{
		"ended by the tool":           {ends: true, want: true},
		"the agent wrote after it":    {ends: true, after: "Done."},
		"a tool that does not end it": {after: "Done."},
	} {
		t.Run(name, func(t *testing.T) {
			sid := "conv-ends-" + strings.ReplaceAll(name, " ", "-")
			appendEv := func(ev sessionstore.Event) uint64 {
				ev.SessionID, ev.AppID, ev.UserID = sid, "support", "ada"
				seq, err := bus.AppendDurable(context.Background(), ev)
				if err != nil {
					t.Fatal(err)
				}
				return seq
			}
			appendEv(sessionstore.Event{Type: sessionstore.EventSessionStarted, Meta: &sessionstore.MetaPayload{Workdir: t.TempDir()}})
			asked := appendEv(sessionstore.Event{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: "anything new?"}})
			appendEv(sessionstore.Event{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant", Content: "Let me look."}})
			appendEv(sessionstore.Event{Type: sessionstore.EventToolCall, Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "shop.no_reply"}})
			appendEv(sessionstore.Event{Type: sessionstore.EventToolResult, Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "shop.no_reply", Status: "completed", Metadata: map[string]any{"ends_turn": c.ends}}})
			if c.after != "" {
				appendEv(sessionstore.Event{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant", Content: c.after}})
			}
			out := d.v1Await(httptest.NewRequest("GET", "/", nil), sid, asked, "", 10)
			if out["status"] != "completed" || out["ended_by_tool"] != c.want {
				t.Fatalf("%v", out)
			}
		})
	}
}

func TestV1Files_DiffAndReviewApproveAndRejectAllOrSelected(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	sb := servicebus.New()
	if err := sb.Register(workspace.New()); err != nil {
		t.Fatal(err)
	}
	x.d.sessionStore = bus
	x.d.sessionPaths = paths
	x.d.bus = sb

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["coder"]`)
	serverAuth := map[string]string{"Authorization": "Bearer " + sk}
	rec, minted := x.do(t, "POST", "/v1/users/dev/token", serverAuth, `{}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint: %d %v", rec.Code, minted)
	}
	clientAuth := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}

	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "dev")
	owner := embedUserPrefix + u.ID
	wd := t.TempDir()
	orig := filepath.Join(wd, "src", "token.mjs")
	targetFile := filepath.Join(wd, "target", "deploy.yaml")
	if err := os.MkdirAll(filepath.Dir(orig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(targetFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orig, []byte("export const active = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetFile, []byte("env: prod\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := x.d.invokeWorkspace(context.Background(), "baseline", wd, nil); err != nil {
		t.Fatal(err)
	}
	sid := "conv-diff-01"
	if _, err := bus.AppendDurable(context.Background(), sessionstore.Event{
		Type: sessionstore.EventSessionStarted, SessionID: sid, AppID: "coder", UserID: owner,
		Meta: &sessionstore.MetaPayload{Workdir: wd},
	}); err != nil {
		t.Fatal(err)
	}

	rec, listOut := x.do(t, "GET", "/v1/conversations/"+sid+"/files?q=target/deploy.yaml", clientAuth, "")
	if rec.Code != http.StatusOK || len(listOut["data"].([]any)) != 1 {
		t.Fatalf("expected target/deploy.yaml to remain visible in file list, got: %d %v", rec.Code, listOut)
	}

	if err := os.WriteFile(orig, []byte("export const active = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, diffOut := x.do(t, "GET", "/v1/conversations/"+sid+"/files/diff", clientAuth, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /files/diff: %d %v", rec.Code, diffOut)
	}
	files, _ := diffOut["data"].([]any)
	if len(files) != 1 {
		t.Fatalf("expected 1 modified file, got: %v", diffOut)
	}
	legacyFiles, _ := diffOut["files"].([]any)
	if len(legacyFiles) != 1 {
		t.Fatalf("expected files array alongside data, got: %v", diffOut)
	}
	combinedDiff, _ := diffOut["diff"].(string)
	if !strings.Contains(combinedDiff, "+export const active = 2") {
		t.Fatalf("expected combined diff field on response, got: %q", combinedDiff)
	}
	f0 := files[0].(map[string]any)
	if f0["path"] != "src/token.mjs" || !strings.Contains(f0["diff"].(string), "+export const active = 2") {
		t.Fatalf("expected normalized diff field on file item, got: %v", f0)
	}

	rec, rejOut := x.do(t, "POST", "/v1/conversations/"+sid+"/files/review", clientAuth, `{"action":"reject"}`)
	if rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusBadRequest {
		t.Fatalf("reject without paths nor all must be refused, got %d %v", rec.Code, rejOut)
	}
	if raw, _ := os.ReadFile(orig); string(raw) != "export const active = 2\n" {
		t.Fatalf("a refused reject changed the file: %q", string(raw))
	}
	rec, rejOut = x.do(t, "POST", "/v1/conversations/"+sid+"/files/review", clientAuth, `{"action":"reject","all":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /files/review reject all: %d %v", rec.Code, rejOut)
	}
	rawAfterReject, _ := os.ReadFile(orig)
	if string(rawAfterReject) != "export const active = 1\n" {
		t.Fatalf("reject all did not restore baseline content: %q", string(rawAfterReject))
	}

	if err := os.WriteFile(orig, []byte("export const active = 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, appOut := x.do(t, "POST", "/v1/conversations/"+sid+"/files/review", clientAuth, `{"action":"approve"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /files/review approve all: %d %v", rec.Code, appOut)
	}
	rec, diffAfter := x.do(t, "GET", "/v1/conversations/"+sid+"/files/diff", clientAuth, "")
	if rec.Code != http.StatusOK || len(diffAfter["data"].([]any)) != 0 || len(diffAfter["files"].([]any)) != 0 || diffAfter["diff"] != "" {
		t.Fatalf("expected 0 pending changes and empty combined diff after approve all, got: %d %v", rec.Code, diffAfter)
	}
}

func TestV1OKCompressed_PooledGzipRoundTripsCleanly(t *testing.T) {
	payload := map[string]any{
		"data": strings.Repeat("optimized low-bandwidth 4g payload ", 120),
	}
	for i := 0; i < 8; i++ {
		req := httptest.NewRequest(http.MethodGet, "/v1/conversations/c1/messages", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		v1OKCompressed(rec, req, http.StatusOK, payload)
		if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
			t.Fatalf("iter %d: Content-Encoding = %q, want gzip", i, got)
		}
		gr, err := gzip.NewReader(rec.Body)
		if err != nil {
			t.Fatalf("iter %d: gzip.NewReader: %v", i, err)
		}
		raw, err := io.ReadAll(gr)
		_ = gr.Close()
		if err != nil {
			t.Fatalf("iter %d: ReadAll: %v", i, err)
		}
		var decoded map[string]string
		if err := json.Unmarshal(raw, &decoded); err != nil || decoded["data"] != payload["data"] {
			t.Fatalf("iter %d: round-trip mismatch: err=%v", i, err)
		}
	}
}

func TestV1SessionContainsQuery_ScansColdJournalWithoutHydratingState(t *testing.T) {
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	d := signingTestDaemon()
	d.sessionStore = bus
	d.sessionPaths = paths

	sid := "cold-search-01"
	if _, err := bus.AppendDurable(context.Background(), sessionstore.Event{
		Type: sessionstore.EventSessionStarted, SessionID: sid, AppID: "coder", UserID: "u1",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.AppendDurable(context.Background(), sessionstore.Event{
		Type: sessionstore.EventUserMessage, SessionID: sid, AppID: "coder", UserID: "u1",
		Message: &sessionstore.MessagePayload{Role: "user", Content: "optimiser la consommation RAM pour Abidjan et Dakar"},
	}); err != nil {
		t.Fatal(err)
	}
	bus.Drop(sid)
	if _, loaded := bus.LoadedState(sid); loaded {
		t.Fatal("expected session to be evicted before cold search")
	}

	if !d.v1SessionContainsQuery(sid, "abidjan") {
		t.Fatal("expected cold journal scan to match 'abidjan'")
	}
	if d.v1SessionContainsQuery(sid, "nonexistent_token_xyz") {
		t.Fatal("unexpected match for absent query")
	}
	if _, loaded := bus.LoadedState(sid); loaded {
		t.Fatal("cold journal search must not hydrate and retain SessionState in memory")
	}
}

func BenchmarkV1OKCompressed_PooledGzip_64KB(b *testing.B) {
	payload := map[string]any{
		"data": strings.Repeat(`{"id":"42","role":"assistant","content":"optimisation memoire et vitesse du daemon tided"}`+"\n", 700),
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/conversations/c1/messages?include=parts", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		v1OKCompressed(rec, req, http.StatusOK, payload)
	}
}
