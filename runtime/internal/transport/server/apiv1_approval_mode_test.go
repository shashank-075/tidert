package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1Approval_AModeOnlyFollowsAPlanAndIsUndoneWhenTheApprovalFails(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)
	_, minted := x.do(t, "POST", "/v1/users/claire/token", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	auth := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}
	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "claire")
	owner := embedUserPrefix + u.ID
	sid := "conv-approval-mode"
	ctx := context.Background()
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventSessionStarted},
		{Type: sessionstore.EventSystemMessage, Message: &sessionstore.MessagePayload{Role: "system", Content: "Mode switched to: plan", Extra: map[string]any{"source": "mode_switch", "mode_id": "plan"}}},
		{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "ap-tool-1", Kind: "tool", ToolName: "delete_file", Status: "pending"}},
		{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "ap-plan-1", Kind: "question", Status: "pending", Payload: map[string]any{"response_type": "plan", "content": "## Plan"}}},
	} {
		ev.SessionID, ev.AppID, ev.UserID = sid, "shop", owner
		if _, err := bus.AppendDurable(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	mode := func() string {
		st, err := bus.State(sid)
		if err != nil {
			t.Fatal(err)
		}
		return st.Snapshot().ActiveMode
	}
	if mode() != "plan" {
		t.Fatalf("seeded mode %q", mode())
	}

	approveCalls := 0
	inner := chi.NewRouter()
	inner.Post("/api/apps/shop/approve", func(w http.ResponseWriter, r *http.Request) {
		approveCalls++
		writeError(w, http.StatusConflict, "approval_closed", "already decided")
	})
	x.d.v1Handler = inner

	if rec, out := x.do(t, "POST", "/v1/conversations/"+sid+"/approvals/ap-tool-1", auth, `{"decision":"approve","mode":"build"}`); rec.Code != http.StatusUnprocessableEntity || approveCalls != 0 || mode() != "plan" {
		t.Fatalf("a mode on a tool approval was accepted: %d %v calls=%d mode=%q", rec.Code, out, approveCalls, mode())
	}
	if rec, out := x.do(t, "POST", "/v1/conversations/"+sid+"/approvals/ap-plan-1", auth, `{"decision":"approve","mode":"build"}`); rec.Code < 300 || approveCalls != 1 {
		t.Fatalf("a failed plan approval reported success: %d %v calls=%d", rec.Code, out, approveCalls)
	}
	if got := mode(); got != "plan" {
		t.Fatalf("the mode stayed %q after the approval failed, want plan", got)
	}
}
