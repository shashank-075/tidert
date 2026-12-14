package rag

import (
	"context"
	"testing"
)

func TestBM25_RanksKeywordDoc(t *testing.T) {
	b := NewBM25()
	b.Add("a", "the quick brown fox jumps")
	b.Add("b", "kubernetes deployment rollout strategy")
	b.Add("c", "a slow green turtle walks")
	hits := b.Search("kubernetes deployment", 3)
	if len(hits) == 0 || hits[0].ID != "b" {
		t.Fatalf("BM25 top = %+v, want id b", hits)
	}
}

func TestBM25_ReAddReplaces(t *testing.T) {
	b := NewBM25()
	b.Add("x", "alpha beta")
	b.Add("x", "gamma delta")
	if b.Len() != 1 {
		t.Fatalf("len = %d, want 1 (re-add must replace)", b.Len())
	}
	if hits := b.Search("alpha", 5); len(hits) != 0 {
		t.Errorf("stale term still indexed: %+v", hits)
	}
	if hits := b.Search("gamma", 5); len(hits) != 1 {
		t.Errorf("new term not indexed: %+v", hits)
	}
}

func TestRRF_FusesAndWeights(t *testing.T) {
	sem := []string{"s1", "s2", "s3"}
	bm := []string{"b1", "s2", "b2"}

	fused := rrfFuse([][]string{sem, bm}, []float64{1, 1}, 5)
	if len(fused) == 0 || fused[0] != "s2" {
		t.Fatalf("fused top = %v, want s2 first", fused)
	}

	fusedW := rrfFuse([][]string{sem, bm}, []float64{0.1, 10}, 5)
	if indexOf(fusedW, "b1") > indexOf(fusedW, "s1") {
		t.Errorf("weighting failed: %v (b1 should beat s1)", fusedW)
	}
}

func TestEngine_BM25Mode(t *testing.T) {
	cfg, _ := ParseConfig(map[string]any{"pipeline": map[string]any{"retrieval": "bm25"}})
	eng := NewEngine(cfg, newFakeBackend(), fakeEmbedder{dim: 64}, nil)
	ctx := context.Background()
	_, err := eng.Ingest(ctx, "kb", "kubernetes deployment guide. chocolate cake recipe. nightly database backups.", "doc")
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	hits, err := eng.Query(ctx, "kb", "kubernetes deployment", 3)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("bm25 returned no hits")
	}
}

func TestEngine_ColdStartRebuildsKeywordIndex(t *testing.T) {
	cfg, _ := ParseConfig(map[string]any{"pipeline": map[string]any{"retrieval": "bm25"}})
	be := newFakeBackend()
	ctx := context.Background()

	_, _ = NewEngine(cfg, be, fakeEmbedder{dim: 64}, nil).Ingest(ctx, "kb", "alpha beta gamma delta epsilon", "s")
	fresh := NewEngine(cfg, be, fakeEmbedder{dim: 64}, nil)
	hits, err := fresh.Query(ctx, "kb", "gamma", 3)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("cold-start rebuild failed: no bm25 hits after Scan")
	}
}

func indexOf(ss []string, s string) int {
	for i, x := range ss {
		if x == s {
			return i
		}
	}
	return len(ss)
}

func TestBM25_MatchesPluralsAndIgnoresFunctionWords(t *testing.T) {
	b := NewBM25()
	b.Add("pricing", "Starter: $29/month, 1 user. Team: $99/month, 5 users. We do not offer free trials.")
	b.Add("onboarding", "Signup, email verification (the link expires in 24h), workspace creation, then invite teammates.")
	b.Add("refunds", "Full refunds are issued within 30 days of purchase, no questions asked.")
	hits := b.Search("how long do I have to ask for a refund?", 3)
	if len(hits) == 0 || hits[0].ID != "refunds" {
		t.Fatalf("top = %+v, want refunds", hits)
	}
	if hits := b.Search("Remboursé", 3); len(hits) != 0 {
		t.Fatalf("no document mentions it: %+v", hits)
	}
	b.Add("fr", "Les remboursements sont effectués sous 30 jours.")
	if hits := b.Search("remboursement", 3); len(hits) == 0 || hits[0].ID != "fr" {
		t.Fatalf("a French plural must match its singular: %+v", hits)
	}
}

func TestBM25_ARemovedDocumentIsNeverFound(t *testing.T) {
	b := NewBM25()
	b.Add("a", "kubernetes rollout")
	b.Add("b", "kubernetes backup")
	b.Remove("a")
	for _, h := range b.Search("kubernetes rollout", 5) {
		if h.ID == "a" {
			t.Fatalf("removed document found: %+v", h)
		}
	}
	if b.Len() != 1 {
		t.Fatalf("len = %d, want 1", b.Len())
	}
}

func keywordEngine(t *testing.T, be *fakeBackend) *Engine {
	t.Helper()
	cfg, err := ParseConfig(map[string]any{"pipeline": map[string]any{"retrieval": "bm25"}})
	if err != nil {
		t.Fatal(err)
	}
	return NewEngine(cfg, be, fakeEmbedder{dim: 64}, nil)
}

func foundSource(t *testing.T, eng *Engine, kb, query, source string) bool {
	t.Helper()
	hits, err := eng.Query(context.Background(), kb, query, 5)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hits {
		if h.Source == source {
			return true
		}
	}
	return false
}

func TestEngine_KeywordSearchForgetsADeletedSource(t *testing.T) {
	ctx := context.Background()
	eng := keywordEngine(t, newFakeBackend())
	_, _ = eng.Ingest(ctx, "kb", "Full refunds are issued within 30 days.", "refunds.md")
	_, _ = eng.Ingest(ctx, "kb", "Team plan: $99 per month.", "pricing.md")
	if !foundSource(t, eng, "kb", "refund", "refunds.md") {
		t.Fatal("refunds.md not found before the delete")
	}
	if err := eng.DeleteSource(ctx, "kb", "refunds.md"); err != nil {
		t.Fatal(err)
	}
	if foundSource(t, eng, "kb", "refund", "refunds.md") {
		t.Fatal("a deleted document is still found by keyword")
	}
}

func TestEngine_KeywordSearchSeesDocumentsFromBeforeARestart(t *testing.T) {
	ctx := context.Background()
	be := newFakeBackend()
	_, _ = keywordEngine(t, be).Ingest(ctx, "kb", "Full refunds are issued within 30 days.", "refunds.md")
	restarted := keywordEngine(t, be)
	_, _ = restarted.Ingest(ctx, "kb", "Team plan: $99 per month.", "pricing.md")
	if !foundSource(t, restarted, "kb", "refund", "refunds.md") {
		t.Fatal("after a restart and a new ingest, documents from before are not found by keyword")
	}
}

func TestEngine_ADroppedKnowledgeBaseComesBackEmpty(t *testing.T) {
	ctx := context.Background()
	eng := keywordEngine(t, newFakeBackend())
	_, _ = eng.Ingest(ctx, "kb", "Full refunds are issued within 30 days.", "refunds.md")
	_ = foundSource(t, eng, "kb", "refund", "refunds.md")
	if err := eng.DeleteKB(ctx, "kb"); err != nil {
		t.Fatal(err)
	}
	_, _ = eng.Ingest(ctx, "kb", "Team plan: $99 per month.", "pricing.md")
	if foundSource(t, eng, "kb", "refund", "refunds.md") {
		t.Fatal("a document of the dropped knowledge base is still found")
	}
}
