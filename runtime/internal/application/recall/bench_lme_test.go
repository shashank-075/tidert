package recall

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
)

type lmeTurn struct {
	Role      string `json:"role"`
	Content   string `json:"content"`
	HasAnswer bool   `json:"has_answer"`
}

type lmeItem struct {
	Type     string      `json:"question_type"`
	Question string      `json:"question"`
	QDate    string      `json:"question_date"`
	Dates    []string    `json:"haystack_dates"`
	Sessions [][]lmeTurn `json:"haystack_sessions"`
}

func loadLME(t *testing.T) []lmeItem {
	path := os.Getenv("TIDE_BENCH_LME")
	if path == "" {
		t.Skip("TIDE_BENCH_LME is not set")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var items []lmeItem
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	return items
}

func lmeConv(it lmeItem) (benchConv, []int) {
	c := benchConv{byDia: map[string]int{}}
	var gold []int
	for s, sess := range it.Sessions {
		date := ""
		if s < len(it.Dates) {
			date = it.Dates[s]
		}
		for _, tr := range sess {
			if tr.HasAnswer {
				gold = append(gold, len(c.texts))
			}
			c.texts = append(c.texts, "["+date+"] "+tr.Role+": "+tr.Content)
		}
	}
	return c, gold
}

func runLME(t *testing.T, name string, items []lmeItem, budget int, build func(c benchConv) *Index) {
	var full, qs int
	byType := map[string][2]int{}
	for _, it := range items {
		c, gold := lmeConv(it)
		if len(gold) == 0 {
			continue
		}
		ix := build(c)
		view := skipFitView(0, budget, lexicalRank)(ix, c, it.Question)
		all := true
		for _, g := range gold {
			if !view[g] {
				all = false
			}
		}
		qs++
		v := byType[it.Type]
		v[1]++
		if all {
			full++
			v[0]++
		}
		byType[it.Type] = v
	}
	var parts []string
	for k, v := range byType {
		parts = append(parts, k+" "+strconv.FormatFloat(100*float64(v[0])/float64(v[1]), 'f', 1, 64))
	}
	t.Logf("%-26s budget %5d: all evidence in view %.2f%% (%d/%d) | %s", name, budget, 100*float64(full)/float64(qs), full, qs, strings.Join(parts, ", "))
}

func TestBenchLME_Evidence(t *testing.T) {
	items := loadLME(t)
	p := Params{K1: 1.2, B: 0.5}
	for _, budget := range []int{6400, 24000} {
		runLME(t, "bm25 words", items, budget, windowIndex(nil, 0, 0, DefaultParams()))
		runLME(t, "bm25 stem", items, budget, windowIndex(stemAnalyzer(), 0, 0, p))
		runLME(t, "stem window 1/0", items, budget, windowIndex(stemAnalyzer(), 1, 0, p))
		runLME(t, "stem window 2/2", items, budget, windowIndex(stemAnalyzer(), 2, 2, p))
	}
}
