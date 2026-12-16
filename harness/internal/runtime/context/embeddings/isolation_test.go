package embeddings_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime/context/embeddings"
	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

// countingClient embeds like MockClient and counts the texts it was asked for.
type countingClient struct{ texts atomic.Int64 }

func (c *countingClient) Embed(ctx context.Context, texts []string) ([]embeddings.Vector, error) {
	c.texts.Add(int64(len(texts)))
	return embeddings.MockClient{}.Embed(ctx, texts)
}

func (c *countingClient) EmbedModel(ctx context.Context, _, _ string, texts []string) ([]embeddings.Vector, int, error) {
	v, err := c.Embed(ctx, texts)
	return v, 384, err
}

func action(module, name, desc string, risk tool.RiskLevel) policy.AvailableAction {
	return policy.AvailableAction{Module: module, Action: name, Spec: &tool.Spec{
		Name: module + "." + name, Description: desc, RiskLevel: risk,
	}}
}

func waitReady(t *testing.T, a *embeddings.Adapter) {
	t.Helper()
	probe := make([]float32, embeddings.EmbeddingDim)
	probe[0] = 1
	deadline := time.Now().Add(10 * time.Second)
	for a.SearchVector(probe, 1) == nil {
		if time.Now().After(deadline) {
			t.Fatal("semantic index never became ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A tool the gates refuse to the agent is never found: not by its exact name, not by its words, not by meaning.
func TestSearch_NeverReturnsAToolTheAgentIsNotGranted(t *testing.T) {
	universe := []policy.AvailableAction{
		action("billing", "list_invoices", "List the invoices of the account", tool.RiskLow),
		action("billing", "delete_all_invoices", "Delete every invoice of the account", tool.RiskLow),
		action("admin", "drop_database", "Drop the whole database", tool.RiskHigh),
	}
	caps := &schema.CapabilitiesConfig{
		DefaultPolicy: schema.CapAuto,
		MaxRiskLevel:  schema.RiskLevel(tool.RiskMedium),
		Deny:          []schema.CapabilityGrant{{Module: "billing", Actions: []string{"delete_all_invoices"}}},
	}
	idx := index.NewBuilder().Build(true, caps, &schema.Agent{ID: "main"}, universe)
	if len(idx.Tools) != 1 {
		t.Fatalf("the gates must leave only list_invoices to the agent, index holds %d tools", len(idx.Tools))
	}
	a := embeddings.AttachAsync(idx, &countingClient{}, embeddings.ToolSearchModel, "app-gates", nil)
	waitReady(t, a)

	for _, q := range []string{
		"delete_all_invoices", "billing.delete_all_invoices", "delete every invoice of the account",
		"drop_database", "admin.drop_database", "drop the whole database", "invoice", "database",
	} {
		for _, r := range idx.Search(q, 50) {
			if r.Tool.Action == "delete_all_invoices" || r.Tool.Action == "drop_database" {
				t.Errorf("search %q returned %s, which the agent is not granted", q, r.Tool.FQN)
			}
		}
	}
	if got := idx.Search("list invoices", 5); len(got) == 0 || got[0].Tool.Action != "list_invoices" {
		t.Errorf("the granted tool must still be found, got %+v", got)
	}
}

// Vectors computed for one application are never reused for another, even for the same tool text; the same
// application reuses its own.
func TestVectorCache_IsIsolatedByApplication(t *testing.T) {
	universe := []policy.AvailableAction{action("notes", "create_note", "Write a note for the user", tool.RiskLow)}
	caps := &schema.CapabilitiesConfig{DefaultPolicy: schema.CapAuto, MaxRiskLevel: schema.RiskLevel(tool.RiskHigh)}
	build := func(scope string, c *countingClient) {
		idx := index.NewBuilder().Build(true, caps, &schema.Agent{ID: "main"}, universe)
		waitReady(t, embeddings.AttachAsync(idx, c, embeddings.ToolSearchModel, scope, nil))
	}
	first, other, again := &countingClient{}, &countingClient{}, &countingClient{}
	build("isolation-app-a", first)
	build("isolation-app-b", other)
	build("isolation-app-a", again)
	if first.texts.Load() != 1 {
		t.Fatalf("app A embedded %d texts, want 1", first.texts.Load())
	}
	if other.texts.Load() != 1 {
		t.Fatalf("app B embedded %d texts, want 1: it must never read app A's vectors", other.texts.Load())
	}
	if again.texts.Load() != 0 {
		t.Fatalf("app A rebuilt embedded %d texts, want 0: it reuses its own vectors", again.texts.Load())
	}
}

// Until the vectors are ready, search answers at once by keywords; it never waits for the model.
func TestSearch_RanksByKeywordsUntilVectorsAreReady(t *testing.T) {
	universe := []policy.AvailableAction{action("notes", "create_note", "Write a note for the user", tool.RiskLow)}
	caps := &schema.CapabilitiesConfig{DefaultPolicy: schema.CapAuto, MaxRiskLevel: schema.RiskLevel(tool.RiskHigh)}
	idx := index.NewBuilder().Build(true, caps, &schema.Agent{ID: "main"}, universe)
	embeddings.AttachAsync(idx, blockedClient{}, embeddings.ToolSearchModel, "app-slow", nil)
	start := time.Now()
	got := idx.Search("write a note", 5)
	if time.Since(start) > 100*time.Millisecond {
		t.Fatalf("search waited %s for a model that is not ready", time.Since(start))
	}
	if len(got) == 0 || got[0].Tool.Action != "create_note" {
		t.Fatalf("keyword ranking expected while the vectors are not ready, got %+v", got)
	}
}

type blockedClient struct{}

func (blockedClient) Embed(ctx context.Context, _ []string) ([]embeddings.Vector, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (blockedClient) EmbedModel(ctx context.Context, _, _ string, _ []string) ([]embeddings.Vector, int, error) {
	<-ctx.Done()
	return nil, 0, ctx.Err()
}
