package server

import (
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/tidert/tidert/runtime/internal/application/policy/approval"
)

func TestSecretOutcome_TrustsStoreNeverTheAnswer(t *testing.T) {
	stored := map[string]bool{}
	b := &askUserBridge{hasSecret: func(u, a, k string) bool { return stored[u+"/"+a+"/"+k] }}
	req := harness.AskUserRequest{UserID: "u1", SecretKey: "STRIPE_API_KEY"}

	if got := b.secretOutcome(req, "my-agent", approval.ResultApproved); !strings.HasPrefix(got, "NOT SAVED") {
		t.Fatalf("approved without a stored value must read NOT SAVED, got %q", got)
	}
	if got := b.secretOutcome(req, "my-agent", approval.ResultTimeout); !strings.HasPrefix(got, "WAITING") {
		t.Fatalf("timeout = %q", got)
	}
	stored["u1/my-agent/STRIPE_API_KEY"] = true
	got := b.secretOutcome(req, "my-agent", approval.ResultDenied)
	if !strings.HasPrefix(got, "SAVED") || !strings.Contains(got, "{{secret.STRIPE_API_KEY}}") {
		t.Fatalf("stored value must read SAVED, got %q", got)
	}
	if (&askUserBridge{}).secretOutcome(req, "my-agent", approval.ResultApproved) == got {
		t.Fatal("no store wired must never claim SAVED")
	}
}

func TestSecretOutcome_AnAgentAskingForItsOwnSecretIsNotToldToEditItsApp(t *testing.T) {
	b := &askUserBridge{hasSecret: func(u, a, k string) bool { return true }}
	own := b.secretOutcome(harness.AskUserRequest{UserID: "u1", AppID: "shop", SecretKey: "STRIPE_API_KEY"}, "shop", approval.ResultApproved)
	if !strings.HasPrefix(own, "SAVED") || strings.Contains(own, "reload_app") || strings.Contains(own, "app.yaml") {
		t.Fatalf("an agent that cannot edit its app is told to: %q", own)
	}
	built := b.secretOutcome(harness.AskUserRequest{UserID: "u1", AppID: "builder", SecretKey: "STRIPE_API_KEY"}, "shop", approval.ResultApproved)
	if !strings.Contains(built, "reload_app") {
		t.Fatalf("the builder loses its next step: %q", built)
	}
}
