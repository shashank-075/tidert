package index_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

type fakeReranker struct {
	order []string
	err   error
	wait  time.Duration
	panic bool
	seen  []index.RerankCandidate
}

func (f *fakeReranker) Rerank(ctx context.Context, _ string, c []index.RerankCandidate) ([]index.Ranked, error) {
	f.seen = c
	if f.panic {
		panic("decision model bug")
	}
	if f.wait > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(f.wait):
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	out := make([]index.Ranked, len(f.order))
	for i, fqn := range f.order {
		out[i] = index.Ranked{FQN: fqn, Score: 1 - float64(i)/10}
	}
	return out, nil
}

func invoiceIndex(t *testing.T) *index.ToolIndex {
	t.Helper()
	mk := func(name, desc string) policy.AvailableAction {
		return policy.AvailableAction{Module: "billing", Action: name, Spec: &tool.Spec{Name: "billing." + name, Description: desc, RiskLevel: tool.RiskLow}}
	}
	universe := []policy.AvailableAction{
		mk("list_invoices", "List the invoices of the account."),
		mk("record_invoice_payment", "Record a payment received on an invoice."),
		mk("void_invoice", "Void an invoice that was sent."),
		policy.AvailableAction{Module: "admin", Action: "wipe_invoices", Spec: &tool.Spec{Name: "admin.wipe_invoices", Description: "Delete every invoice.", RiskLevel: tool.RiskHigh}},
	}
	caps := &schema.CapabilitiesConfig{DefaultPolicy: schema.CapAuto, MaxRiskLevel: schema.RiskLevel(tool.RiskMedium)}
	return index.NewBuilder().Build(true, caps, &schema.Agent{ID: "main"}, universe)
}

func TestRerank_ReordersTheBestCandidates(t *testing.T) {
	idx := invoiceIndex(t)
	f := &fakeReranker{order: []string{"billing.record_invoice_payment"}}
	idx.Reranker = f
	res, info := idx.SearchWithInfo(context.Background(), "invoice", 5)
	if info.Ranking != "decision" || info.Decision != "ok" {
		t.Fatalf("info = %+v", info)
	}
	if len(res) == 0 || res[0].Tool.FQN != "billing.record_invoice_payment" || res[0].Match != "decision" {
		t.Fatalf("first = %+v, want the decision model's pick", res)
	}
	if len(res) != 3 {
		t.Fatalf("the tools the model did not place must stay, after its picks: %d results", len(res))
	}
	for _, c := range f.seen {
		if c.FQN == "admin.wipe_invoices" {
			t.Fatal("the decision model was sent a tool the agent is not granted")
		}
	}
}

func TestRerank_FailureOrTimeoutKeepsTheLocalOrder(t *testing.T) {
	want := invoiceIndex(t).Search("invoice", 5)
	for name, f := range map[string]*fakeReranker{
		"error":   {err: errors.New("down")},
		"timeout": {order: []string{"billing.void_invoice"}, wait: time.Second},
		"empty":   {},
		"panic":   {panic: true},
	} {
		idx := invoiceIndex(t)
		idx.Reranker = f
		idx.RerankTimeout = 50 * time.Millisecond
		start := time.Now()
		got, info := idx.SearchWithInfo(context.Background(), "invoice", 5)
		if time.Since(start) > 500*time.Millisecond {
			t.Errorf("%s: search waited %s past the timeout", name, time.Since(start))
		}
		if info.Ranking == "decision" || info.Decision == "ok" {
			t.Errorf("%s: info = %+v", name, info)
		}
		if len(got) != len(want) {
			t.Fatalf("%s: %d results, want %d", name, len(got), len(want))
		}
		for i := range got {
			if got[i].Tool.FQN != want[i].Tool.FQN {
				t.Errorf("%s: result %d = %s, want the local order %s", name, i, got[i].Tool.FQN, want[i].Tool.FQN)
			}
		}
	}
}

func TestRerank_UnknownToolsFromTheModelAreIgnored(t *testing.T) {
	idx := invoiceIndex(t)
	idx.Reranker = &fakeReranker{order: []string{"admin.wipe_invoices", "billing.void_invoice"}}
	res, _ := idx.SearchWithInfo(context.Background(), "invoice", 5)
	for _, r := range res {
		if r.Tool.FQN == "admin.wipe_invoices" {
			t.Fatal("a tool outside the candidates came back from the decision model")
		}
	}
	if res[0].Tool.FQN != "billing.void_invoice" {
		t.Errorf("first = %s", res[0].Tool.FQN)
	}
}
