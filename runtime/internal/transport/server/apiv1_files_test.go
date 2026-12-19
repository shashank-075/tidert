package server

import (
	"context"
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
	if err := os.MkdirAll(filepath.Dir(orig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orig, []byte("export const active = 1\n"), 0o644); err != nil {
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
	if rec.Code != http.StatusOK || len(diffAfter["data"].([]any)) != 0 {
		t.Fatalf("expected 0 pending changes after approve all, got: %d %v", rec.Code, diffAfter)
	}
}
