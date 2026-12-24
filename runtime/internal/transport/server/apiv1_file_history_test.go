package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/core/servicebus"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/modules/workspace"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1Files_HistoryGivesTheRevisionThatRevertTakes(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	sb := servicebus.New()
	if err := sb.Register(workspace.New()); err != nil {
		t.Fatal(err)
	}
	x.d.sessionStore, x.d.sessionPaths, x.d.bus = bus, paths, sb

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["coder"]`)
	_, minted := x.do(t, "POST", "/v1/users/dev/token", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	auth := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}
	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "dev")

	wd := t.TempDir()
	file := filepath.Join(wd, "src", "app.ts")
	write := func(s string) {
		if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.MkdirAll(filepath.Dir(file), 0o755)
	write("let v = 0\n")
	if _, err := x.d.invokeWorkspace(context.Background(), "baseline", wd, nil); err != nil {
		t.Fatal(err)
	}
	sid := "conv-hist"
	_, _ = bus.AppendDurable(context.Background(), sessionstore.Event{Type: sessionstore.EventSessionStarted, SessionID: sid, AppID: "coder", UserID: embedUserPrefix + u.ID, Meta: &sessionstore.MetaPayload{Workdir: wd}})

	for _, v := range []string{"let v = 1\n", "let v = 2\n"} {
		write(v)
		if rec, out := x.do(t, "POST", "/v1/conversations/"+sid+"/files/review", auth, `{"action":"approve"}`); rec.Code != http.StatusOK {
			t.Fatalf("approve: %d %v", rec.Code, out)
		}
	}
	rec, out := x.do(t, "GET", "/v1/conversations/"+sid+"/files/history?path=src/app.ts", auth, "")
	revs, _ := out["data"].([]any)
	if rec.Code != http.StatusOK || out["path"] != "src/app.ts" || len(revs) < 2 {
		t.Fatalf("history: %d %v", rec.Code, out)
	}
	var second float64
	for _, r := range revs {
		row := r.(map[string]any)
		if row["approved_at"] == nil || row["revision"] == nil || row["additions"] == nil {
			t.Fatalf("a revision says its number, when it was approved and what it changed: %v", row)
		}
		second = row["revision"].(float64)
	}
	if rec, out := x.do(t, "POST", "/v1/conversations/"+sid+"/files/review", auth, `{"action":"revert","path":"src/app.ts","revision":`+strconv.Itoa(int(second)-1)+`}`); rec.Code != http.StatusOK {
		t.Fatalf("revert to the revision before: %d %v", rec.Code, out)
	}
	if raw, _ := os.ReadFile(file); string(raw) != "let v = 1\n" {
		t.Fatalf("revert wrote %q, want the content of that revision", raw)
	}
	if rec, out := x.do(t, "GET", "/v1/conversations/"+sid+"/files/history?path=../etc/passwd", auth, ""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a path out of the workspace: %d %v", rec.Code, out)
	}
}
