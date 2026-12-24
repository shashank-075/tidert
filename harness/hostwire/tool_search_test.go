package hostwire

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/decision"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
)

func TestDecisionReranker_OffUnlessEnabledWithAURL(t *testing.T) {
	if _, ok := decisionReranker(false, decisionModel{URL: "https://gw.example"}); ok {
		t.Fatal("the decision model must be off by default")
	}
	if _, ok := decisionReranker(true, decisionModel{}); ok {
		t.Fatal("enabled without a url must stay off")
	}
	t.Setenv("TEST_DECISION_KEY", "k-123")
	rr, ok := decisionReranker(true, decisionModel{URL: " https://gw.example/v1/decisions ", Model: "jev-1.13.0", Env: "TEST_DECISION_KEY"})
	if !ok {
		t.Fatal("enabled with a url must be on")
	}
	if m := rr.Model.(*decision.SystemOne); m.URL != "https://gw.example/v1/decisions" || m.Model != "jev-1.13.0" || m.APIKey != "k-123" {
		t.Fatalf("decision model = %+v", m)
	}
}

func TestNewGuard_WithoutAURLHasNoModel(t *testing.T) {
	if g := newGuard(decisionModel{Use: "guard"}, 0); g == nil || g.Model != nil {
		t.Fatalf("guard = %+v: it must exist so that guarded calls follow on_failure, and hold no model", g)
	}
	if g := newGuard(decisionModel{Use: "guard", URL: "https://gw.example"}, 0); g.Model == nil {
		t.Fatal("a url must give the guard its model")
	}
}

// A gateway files each decision under the user who sent it, so the runtime sends that user's token when told to, and
// keeps it from any other service.
func TestDecisionModel_SendsTheUsersTokenOnlyWhenToldTo(t *testing.T) {
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = r.Header.Get("authorization")
		_, _ = w.Write([]byte(`{"answers":{"tool":{"probabilities":{"pay":0.9}}}}`))
	}))
	defer srv.Close()
	t.Setenv("TEST_DECISION_KEY", "k-123")
	user := llm.WithUserJWT(context.Background(), "token-of-ada")
	for name, c := range map[string]struct {
		userToken bool
		ctx       context.Context
		want      string
	}{
		"off, the default":             {false, user, "Bearer k-123"},
		"on":                           {true, user, "Bearer token-of-ada"},
		"on, a turn without its token": {true, context.Background(), "Bearer k-123"},
	} {
		rr, _ := decisionReranker(true, decisionModel{URL: srv.URL, Env: "TEST_DECISION_KEY", UserToken: c.userToken})
		if _, err := rr.Rerank(c.ctx, "pay an invoice", []index.RerankCandidate{{FQN: "billing.pay", Name: "pay"}}); err != nil {
			t.Fatal(err)
		}
		if sent != c.want {
			t.Errorf("%s: sent %q, want %q", name, sent, c.want)
		}
	}
}

// The gateway shows what each app spends on decisions, so it is told which app, session and agent each one is for. Another
// service is told nothing about them.
func TestDecisionModel_NamesTheAppOnlyToTheGateway(t *testing.T) {
	var sent http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = r.Header
		_, _ = w.Write([]byte(`{"answers":{"tool":{"probabilities":{"pay":0.9}}}}`))
	}))
	defer srv.Close()
	ctx := decision.WithCaller(llm.WithUserJWT(context.Background(), "token-of-ada"), decision.Caller{AppID: "shop", SessionID: "s-1", AgentID: "seller"})
	for _, gateway := range []bool{true, false} {
		rr, _ := decisionReranker(true, decisionModel{Use: "tool search", URL: srv.URL, UserToken: gateway, AppNamespace: "production"})
		if _, err := rr.Rerank(ctx, "pay an invoice", []index.RerankCandidate{{FQN: "billing.pay", Name: "pay"}}); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{
			"X-Runtime-App-Id": "production/shop", "X-Runtime-Session-Id": "s-1", "X-Runtime-Agent-Id": "seller", "X-Runtime-Agent-Role": "tool_search",
		} {
			if !gateway {
				want = ""
			}
			if got := sent.Get(name); got != want {
				t.Errorf("gateway %v: %s = %q, want %q", gateway, name, got, want)
			}
		}
	}
}
