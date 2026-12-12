package recall

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type locomoTurn struct {
	Speaker string `json:"speaker"`
	DiaID   string `json:"dia_id"`
	Text    string `json:"text"`
	Caption string `json:"blip_caption"`
}

type locomoQA struct {
	Question string   `json:"question"`
	Evidence []string `json:"evidence"`
	Category int      `json:"category"`
}

type locomoSample struct {
	ID   string                     `json:"sample_id"`
	Conv map[string]json.RawMessage `json:"conversation"`
	QA   []locomoQA                 `json:"qa"`
}

type benchConv struct {
	id    string
	texts []string
	byDia map[string]int
	qa    []locomoQA
}

var sessionKey = regexp.MustCompile(`^session_(\d+)$`)

func loadLocomo(t *testing.T) []benchConv {
	path := os.Getenv("TIDE_BENCH_LOCOMO")
	if path == "" {
		t.Skip("TIDE_BENCH_LOCOMO is not set")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var samples []locomoSample
	if err := json.Unmarshal(raw, &samples); err != nil {
		t.Fatal(err)
	}
	var out []benchConv
	for _, s := range samples {
		var nums []int
		for k := range s.Conv {
			if m := sessionKey.FindStringSubmatch(k); m != nil {
				n, _ := strconv.Atoi(m[1])
				nums = append(nums, n)
			}
		}
		sort.Ints(nums)
		c := benchConv{id: s.ID, byDia: map[string]int{}, qa: s.QA}
		for _, n := range nums {
			var date string
			_ = json.Unmarshal(s.Conv[fmt.Sprintf("session_%d_date_time", n)], &date)
			var turns []locomoTurn
			_ = json.Unmarshal(s.Conv[fmt.Sprintf("session_%d", n)], &turns)
			for _, tr := range turns {
				text := tr.Speaker + ": " + tr.Text
				if tr.Caption != "" {
					text += " [shares a photo: " + tr.Caption + "]"
				}
				c.byDia[tr.DiaID] = len(c.texts)
				c.texts = append(c.texts, "["+date+"] "+text)
			}
		}
		out = append(out, c)
	}
	return out
}

func benchToks(s string) int { return len(s)/4 + 1 }

type viewFn func(ix *Index, c benchConv, question string) map[int]bool

func ragView(recent, budget int, rank func(ix *Index, q string, n int) []Hit) viewFn {
	return func(ix *Index, c benchConv, q string) map[int]bool {
		n := len(c.texts)
		keep := map[int]bool{}
		used := 0
		for i := max(n-recent, 0); i < n; i++ {
			keep[i] = true
			used += benchToks(c.texts[i])
		}
		for _, h := range rank(ix, q, n) {
			if keep[h.Doc] {
				continue
			}
			cost := benchToks(c.texts[h.Doc])
			if used+cost > budget {
				break
			}
			used += cost
			keep[h.Doc] = true
		}
		return keep
	}
}

func evidenceInView(c benchConv, qa locomoQA, view map[int]bool) (all bool, found, total int) {
	all = true
	for _, e := range qa.Evidence {
		for _, id := range strings.Split(e, ";") {
			i, ok := c.byDia[strings.TrimSpace(id)]
			if !ok {
				continue
			}
			total++
			if view[i] {
				found++
			} else {
				all = false
			}
		}
	}
	return all && total > 0, found, total
}

func runLocomo(t *testing.T, name string, convs []benchConv, build func(c benchConv) *Index, view viewFn) {
	var full, qs, found, total int
	var per []string
	for _, c := range convs {
		ix := build(c)
		cf, cq := 0, 0
		for _, qa := range c.qa {
			if qa.Category < 1 || qa.Category > 4 {
				continue
			}
			all, f, tot := evidenceInView(c, qa, view(ix, c, qa.Question))
			if tot == 0 {
				continue
			}
			cq++
			found += f
			total += tot
			if all {
				cf++
			}
		}
		full += cf
		qs += cq
		per = append(per, fmt.Sprintf("%s %.1f%%", c.id, 100*float64(cf)/float64(cq)))
	}
	t.Logf("%-28s all evidence in view %.2f%% (%d/%d), evidence turns %.2f%% | %s", name, 100*float64(full)/float64(qs), full, qs, 100*float64(found)/float64(total), strings.Join(per, ", "))
}

func plainIndex(a Analyzer) func(c benchConv) *Index {
	return func(c benchConv) *Index {
		ix := NewIndex(DefaultParams(), a)
		for i, s := range c.texts {
			ix.Add(Doc{Seq: uint64(i + 1), Text: s})
		}
		return ix
	}
}

func lexicalRank(ix *Index, q string, n int) []Hit { return ix.Lexical(q, n) }

func TestBenchLocomo_Evidence(t *testing.T) {
	convs := loadLocomo(t)
	budget := 6400
	if v, err := strconv.Atoi(os.Getenv("TIDE_BENCH_BUDGET")); err == nil && v > 0 {
		budget = v
	}
	runLocomo(t, "bm25 (paper setup)", convs, plainIndex(nil), ragView(40, budget, lexicalRank))
}
