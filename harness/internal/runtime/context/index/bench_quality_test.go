package index

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

// TestSearchQualityBench measures search against a labelled set kept outside the repository:
// TIDE_TOOLSEARCH_BENCH=<dir> with catalog.json ([{name, description, params}]) and gold.json ([{query, tools}]).
func TestSearchQualityBench(t *testing.T) {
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
	read := func(name string, v any) {
		b, err := os.ReadFile(dir + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatal(err)
		}
	}
	read("catalog.json", &catalog)
	read("gold.json", &gold)

	b := NewBuilder()
	idx := &ToolIndex{Tools: map[string]*IndexedTool{}, Categories: map[string][]string{}, synonyms: b.Synonyms}
	for _, c := range catalog {
		it := &IndexedTool{FQN: "app." + c.Name, Module: "app", Action: c.Name, Description: c.Description}
		if props, ok := c.Params["properties"].(map[string]any); ok {
			names := make([]string, 0, len(props))
			for p := range props {
				names = append(names, p)
			}
			sort.Strings(names)
			for _, p := range names {
				it.Params = append(it.Params, tool.ParamSpec{Name: p})
			}
		}
		idx.Tools[it.FQN] = it
		idx.addKeywordDoc(it)
	}

	ks := []int{1, 4, 8}
	hit := map[int]int{}
	labelled, out := 0, []string{}
	for _, g := range gold {
		if len(g.Tools) == 0 {
			continue
		}
		labelled++
		res := idx.Search(g.Query, 8)
		rank := 0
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
		if rank == 0 || rank > 4 {
			top := []string{}
			for i, r := range res {
				if i < 3 {
					top = append(top, r.Tool.Action)
				}
			}
			out = append(out, fmt.Sprintf("MISS %q want %v got %v", g.Query, g.Tools, top))
		}
	}
	for _, k := range ks {
		t.Logf("recall@%d = %d/%d (%.1f%%)", k, hit[k], labelled, 100*float64(hit[k])/float64(labelled))
	}
	if os.Getenv("TIDE_TOOLSEARCH_BENCH_MISSES") != "" {
		t.Log("\n" + strings.Join(out, "\n"))
	}
}
