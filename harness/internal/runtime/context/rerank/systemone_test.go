package rerank_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/context/rerank"
	"github.com/tidert/tidert/harness/internal/runtime/decision"
)

func candidates() []index.RerankCandidate {
	return []index.RerankCandidate{
		{FQN: "billing.list_invoices", Name: "list_invoices", Description: "List the invoices."},
		{FQN: "billing.record_payment", Name: "record_payment", Description: "Record a payment on an invoice."},
	}
}

func TestSystemOne_SendsOneChoiceQuestionAndOrdersByProbability(t *testing.T) {
	var got map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"answers":{"tool":{"choice":"record_payment","probabilities":{"record_payment":0.9,"list_invoices":0.1,"unknown_tool":0.5}}}}`))
	}))
	defer srv.Close()
	s := &rerank.SystemOne{Model: &decision.SystemOne{URL: srv.URL, APIKey: "k", Model: "jev-1.13.0"}}
	ranked, err := s.Rerank(context.Background(), "mark invoice as paid", candidates())
	if err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer k" {
		t.Errorf("authorization = %q", auth)
	}
	if got["model"] != "jev-1.13.0" || got["state"].(map[string]any)["request"] != "mark invoice as paid" {
		t.Errorf("request = %v", got)
	}
	crit := got["questions"].(map[string]any)["tool"].(map[string]any)["criteria"].(map[string]any)
	if len(crit) != 2 || crit["record_payment"] != "Record a payment on an invoice." {
		t.Errorf("criteria = %v", crit)
	}
	if len(ranked) != 2 || ranked[0].FQN != "billing.record_payment" || ranked[1].FQN != "billing.list_invoices" {
		t.Fatalf("ranked = %+v: the model may only rank the candidates it was given, most likely first", ranked)
	}
}

func TestSystemOne_ErrorsNeverCarryTheKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad key "+r.Header.Get("authorization"), http.StatusUnauthorized)
	}))
	defer srv.Close()
	_, err := (&rerank.SystemOne{Model: &decision.SystemOne{URL: srv.URL, APIKey: "secret-value"}}).Rerank(context.Background(), "q", candidates())
	if err == nil || strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("error %v must exist and never carry the key", err)
	}
}

func TestSystemOne_HonoursTheCallersDeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := (&rerank.SystemOne{Model: &decision.SystemOne{URL: srv.URL}}).Rerank(ctx, "q", candidates()); err == nil {
		t.Fatal("a request past the deadline must fail")
	}
	if time.Since(start) > time.Second {
		t.Fatalf("the request outlived its deadline: %s", time.Since(start))
	}
}

func TestSystemOne_MalformedAnswersAreErrors(t *testing.T) {
	for name, body := range map[string]string{
		"not json":         "<html>busy</html>",
		"no answers":       `{"model":"x"}`,
		"no probabilities": `{"answers":{"tool":{"choice":"list_invoices"}}}`,
		"only unknown":     `{"answers":{"tool":{"probabilities":{"other":1}}}}`,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
		ranked, err := (&rerank.SystemOne{Model: &decision.SystemOne{URL: srv.URL}}).Rerank(context.Background(), "q", candidates())
		srv.Close()
		if err == nil && len(ranked) > 0 {
			t.Errorf("%s: got %+v, want an error or nothing so the search keeps its own order", name, ranked)
		}
	}
}
