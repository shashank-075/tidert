package server

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1Approval_ASecretQuestionStoresTheValueAndNeverRecordsIt(t *testing.T) {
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
	sid := "conv-secret-question"
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventSessionStarted},
		{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "ap-secret-1", Kind: "question", Status: "pending", Reason: "Your Stripe key",
			Payload: map[string]any{"response_type": "secret", "secret_key": "STRIPE_API_KEY", "app_id": "shop", "placeholder": "Stripe key", "help_url": "https://example.com/keys"}}},
		{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "ap-plan-1", Kind: "question", Status: "pending", Payload: map[string]any{"response_type": "plan", "content": "## Plan"}}},
	} {
		ev.SessionID, ev.AppID, ev.UserID = sid, "shop", owner
		if _, err := bus.AppendDurable(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	var forwarded []string
	inner := chi.NewRouter()
	inner.Post("/api/apps/shop/approve", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		forwarded = append(forwarded, string(b))
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	x.d.v1Handler = inner
	url := "/v1/conversations/" + sid + "/approvals/"

	_, view := x.do(t, "GET", "/v1/conversations/"+sid, auth, "")
	pending, _ := view["pending_approvals"].([]any)
	var card map[string]any
	for _, p := range pending {
		if m := p.(map[string]any); m["id"] == "ap-secret-1" {
			card = m
		}
	}
	if card["secret_key"] != "STRIPE_API_KEY" || card["help_url"] != "https://example.com/keys" || card["response_type"] != "secret" {
		t.Fatalf("a client cannot render the secret card: %v", card)
	}
	if rec, out := x.do(t, "POST", url+"ap-secret-1", auth, `{"decision":"approve"}`); rec.Code != http.StatusUnprocessableEntity || len(forwarded) != 0 {
		t.Fatalf("approved with no value: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "POST", url+"ap-secret-1", auth, `{"answer":"sk_live_typed"}`); rec.Code != http.StatusUnprocessableEntity || len(forwarded) != 0 {
		t.Fatalf("a value sent as an answer would be recorded: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "POST", url+"ap-plan-1", auth, `{"secret":"x"}`); rec.Code != http.StatusUnprocessableEntity || len(forwarded) != 0 {
		t.Fatalf("a secret on another question was accepted: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "POST", url+"ap-secret-1", auth, `{"secret":"sk_test_51abc"}`); rec.Code >= 300 || len(forwarded) != 1 {
		t.Fatalf("the secret was refused: %d %v", rec.Code, out)
	}
	if v, ok := x.d.ensureSecretStore().get(owner, "shop", "STRIPE_API_KEY"); !ok || v != "sk_test_51abc" {
		t.Fatalf("the value is not in the app's store for this user: %q %v", v, ok)
	}
	if strings.Contains(forwarded[0], "sk_test_51abc") {
		t.Fatalf("the value travels with the decision, which is recorded: %s", forwarded[0])
	}
}
