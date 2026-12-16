package embeddings_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime/context/embeddings"
	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

// vectorTable answers embedding requests from vectors computed beforehand by the real model, by role and text.
type vectorTable map[string]map[string][]float32

func (v vectorTable) Embed(_ context.Context, texts []string) ([]embeddings.Vector, error) {
	return nil, fmt.Errorf("role required")
}

func (v vectorTable) EmbedModel(_ context.Context, _, role string, texts []string) ([]embeddings.Vector, int, error) {
	out := make([]embeddings.Vector, len(texts))
	for i, t := range texts {
		vec, ok := v[role][t]
		if !ok {
			return nil, 0, fmt.Errorf("no %s vector for %q", role, t)
		}
		out[i] = embeddings.Vector(append([]float32(nil), vec...))
	}
	return out, 768, nil
}

// TestSearchQualityBench_Semantic measures the full ranking, semantic side included, against the labelled set kept
// outside the repository: TIDE_TOOLSEARCH_BENCH=<dir> with catalog.json, gold.json and go-vectors.json (the vectors
// the runtime's model computed for every tool text and query).
func TestSearchQualityBench_Semantic(t *testing.T) {
	dir := os.Getenv("TIDE_TOOLSEARCH_BENCH")
	if dir == "" {
		t.Skip("TIDE_TOOLSEARCH_BENCH not set")
	}
	var catalog []struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Params      map[string]any `json:"params"`
	}
	var gold []struct {
		Query string   `json:"query"`
		Tools []string `json:"tools"`
	}
	var vecs vectorTable
	for name, v := range map[string]any{"catalog.json": &catalog, "gold.json": &gold, "go-vectors.json": &vecs} {
		b, err := os.ReadFile(dir + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatal(err)
		}
	}
	universe := make([]policy.AvailableAction, 0, len(catalog))
	for _, c := range catalog {
		spec := &tool.Spec{Name: "app." + c.Name, Description: c.Description, RiskLevel: tool.RiskLow}
		if props, ok := c.Params["properties"].(map[string]any); ok {
			names := make([]string, 0, len(props))
			for p := range props {
				names = append(names, p)
			}
			sort.Strings(names)
			for _, p := range names {
				spec.Params = append(spec.Params, tool.ParamSpec{Name: p})
			}
		}
		universe = append(universe, policy.AvailableAction{Module: "app", Action: c.Name, Spec: spec})
	}
	caps := &schema.CapabilitiesConfig{DefaultPolicy: schema.CapAuto, MaxRiskLevel: schema.RiskLevel(tool.RiskHigh)}
	idx := index.NewBuilder().Build(true, caps, &schema.Agent{ID: "main"}, universe)
	if len(idx.Tools) != len(catalog) {
		t.Fatalf("indexed %d tools of %d", len(idx.Tools), len(catalog))
	}
	a := embeddings.AttachAsync(idx, vecs, embeddings.ToolSearchModel, "bench", nil)
	deadline := time.Now().Add(time.Minute)
	probe := make([]float32, 768)
	probe[0] = 1
	for a.SearchVector(probe, 1) == nil {
		if time.Now().After(deadline) {
			t.Fatal("semantic index not ready")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if v := os.Getenv("TIDE_TOOLSEARCH_TIEBREAK"); v != "" {
		fmt.Sscanf(v, "%g", &index.KeywordTiebreak)
	}
	ks := []int{1, 4, 8, 12, 20}
	hit := map[int]int{}
	labelled, misses := 0, []string{}
	if dump := os.Getenv("TIDE_TOOLSEARCH_DUMP"); dump != "" {
		top := map[string][]string{}
		for _, g := range gold {
			for _, r := range idx.Search(g.Query, 20) {
				top[g.Query] = append(top[g.Query], r.Tool.Action)
			}
		}
		b, _ := json.Marshal(top)
		if err := os.WriteFile(dump, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	half := os.Getenv("TIDE_TOOLSEARCH_HALF")
	for gi, g := range gold {
		if len(g.Tools) == 0 {
			continue
		}
		if (half == "a" && gi%2 == 1) || (half == "b" && gi%2 == 0) {
			continue
		}
		labelled++
		rank := 0
		res := idx.Search(g.Query, 20)
		for i, r := range res {
			for _, want := range g.Tools {
				if r.Tool.Action == want && rank == 0 {
					rank = i + 1
				}
			}
		}
		for _, k := range ks {
			if rank > 0 && rank <= k {
				hit[k]++
			}
		}
		if rank == 0 || rank > 8 {
			top := []string{}
			for i, r := range res {
				if i < 5 {
					top = append(top, r.Tool.Action)
				}
			}
			misses = append(misses, fmt.Sprintf("MISS rank=%d %q want %v got %v", rank, g.Query, g.Tools, top))
		}
	}
	for _, k := range ks {
		t.Logf("recall@%d = %d/%d (%.1f%%)", k, hit[k], labelled, 100*float64(hit[k])/float64(labelled))
	}
	if os.Getenv("TIDE_TOOLSEARCH_BENCH_MISSES") != "" {
		t.Log("\n" + strings.Join(misses, "\n"))
	}
}
