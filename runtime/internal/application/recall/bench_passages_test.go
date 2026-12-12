package recall

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

type qItem struct {
	question string
	answer   string
	gold     []int
	kind     string
}

type corpus struct {
	turns []string
	qs    []qItem
}

func answerString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.Trim(string(raw), `"`)
}

func locomoCorpora(t *testing.T) []corpus {
	convs := loadLocomo(t)
	raw, _ := os.ReadFile(os.Getenv("TIDE_BENCH_LOCOMO"))
	var answers []struct {
		QA []struct {
			Answer json.RawMessage `json:"answer"`
		} `json:"qa"`
	}
	_ = json.Unmarshal(raw, &answers)
	var out []corpus
	for ci, c := range convs {
		cp := corpus{turns: c.texts}
		for qi, qa := range c.qa {
			if qa.Category < 1 || qa.Category > 4 {
				continue
			}
			var gold []int
			for _, e := range qa.Evidence {
				for _, id := range strings.Split(e, ";") {
					if i, ok := c.byDia[strings.TrimSpace(id)]; ok {
						gold = append(gold, i)
					}
				}
			}
			cp.qs = append(cp.qs, qItem{question: qa.Question, answer: answerString(answers[ci].QA[qi].Answer), gold: gold, kind: fmt.Sprint(qa.Category)})
		}
		out = append(out, cp)
	}
	return out
}

func lmeCorpora(t *testing.T) []corpus {
	path := os.Getenv("TIDE_BENCH_LME")
	if path == "" {
		t.Skip("TIDE_BENCH_LME is not set")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var items []struct {
		lmeItem
		Answer json.RawMessage `json:"answer"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	var out []corpus
	for _, it := range items {
		c, gold := lmeConv(it.lmeItem)
		out = append(out, corpus{turns: c.texts, qs: []qItem{{question: it.Question, answer: answerString(it.Answer), gold: gold, kind: it.Type}}})
	}
	return out
}

type unit struct {
	turn  int
	text  string
	index string
}

func turnUnits(turns []string) []unit {
	u := make([]unit, len(turns))
	for i, s := range turns {
		u[i] = unit{turn: i, text: s, index: s}
	}
	return u
}

func passageUnits(turns []string, maxBytes, ctx int) []unit {
	var u []unit
	for i, s := range turns {
		header, body := "", s
		if j := strings.Index(s, "] "); j >= 0 {
			if k := strings.Index(s[j:], ": "); k >= 0 {
				header, body = s[:j+k+2], s[j+k+2:]
			}
		}
		for _, sp := range Split(body, maxBytes) {
			u = append(u, unit{turn: i, text: header + body[sp.Start:sp.End]})
		}
	}
	for i := range u {
		var parts []string
		for j := max(i-ctx, 0); j <= min(i+ctx, len(u)-1); j++ {
			parts = append(parts, u[j].text)
		}
		u[i].index = strings.Join(parts, "\n")
	}
	return u
}

func eligible(c corpus, q qItem) bool {
	a := strings.ToLower(strings.TrimSpace(q.answer))
	if len(a) < 2 || len(q.gold) == 0 {
		return false
	}
	for _, g := range q.gold {
		if strings.Contains(strings.ToLower(c.turns[g]), a) {
			return true
		}
	}
	return false
}

func runAnswer(t *testing.T, name string, cs []corpus, budget int, units func(turns []string) []unit, a Analyzer, p Params) {
	var hit, n int
	byKind := map[string][2]int{}
	for _, c := range cs {
		var qs []qItem
		for _, q := range c.qs {
			if eligible(c, q) {
				qs = append(qs, q)
			}
		}
		if len(qs) == 0 {
			continue
		}
		us := units(c.turns)
		ix := NewIndex(p, a)
		for i, u := range us {
			ix.Add(Doc{Seq: uint64(i + 1), Text: u.index})
		}
		for _, q := range qs {
			used := 0
			var view strings.Builder
			for _, h := range ix.Lexical(q.question, len(us)) {
				cost := benchToks(us[h.Doc].text)
				if used+cost > budget {
					continue
				}
				used += cost
				view.WriteString(strings.ToLower(us[h.Doc].text))
				view.WriteByte('\n')
			}
			n++
			k := byKind[q.kind]
			k[1]++
			if strings.Contains(view.String(), strings.ToLower(strings.TrimSpace(q.answer))) {
				hit++
				k[0]++
			}
			byKind[q.kind] = k
		}
	}
	var parts []string
	for kd, v := range byKind {
		parts = append(parts, fmt.Sprintf("%s %.0f", kd, 100*float64(v[0])/float64(v[1])))
	}
	t.Logf("%-30s budget %5d: answer in view %.2f%% (%d/%d) | %s", name, budget, 100*float64(hit)/float64(n), hit, n, strings.Join(parts, ", "))
}

func TestBenchPassages(t *testing.T) {
	var sets []struct {
		name string
		cs   []corpus
	}
	if os.Getenv("TIDE_BENCH_LOCOMO") != "" {
		sets = append(sets, struct {
			name string
			cs   []corpus
		}{"locomo", locomoCorpora(t)})
	}
	if os.Getenv("TIDE_BENCH_LME") != "" {
		sets = append(sets, struct {
			name string
			cs   []corpus
		}{"lme", lmeCorpora(t)})
	}
	if len(sets) == 0 {
		t.Skip("no dataset")
	}
	p := DefaultParams()
	for _, s := range sets {
		for _, budget := range []int{6400, 24000} {
			runAnswer(t, s.name+" turns", s.cs, budget, turnUnits, nil, p)
			for _, mb := range []int{400, 800, 1600} {
				m := mb
				runAnswer(t, fmt.Sprintf("%s passages %d", s.name, m), s.cs, budget, func(tr []string) []unit { return passageUnits(tr, m, 0) }, nil, p)
				runAnswer(t, fmt.Sprintf("%s passages %d ctx1", s.name, m), s.cs, budget, func(tr []string) []unit { return passageUnits(tr, m, 1) }, nil, p)
			}
		}
	}
}

func passageUnitsCtxBytes(turns []string, maxBytes, ctxBytes int) []unit {
	u := passageUnits(turns, maxBytes, 0)
	for i := range u {
		before, after := "", ""
		room := ctxBytes
		for j := i - 1; j >= 0 && room > 0; j-- {
			t := u[j].text
			if len(t) > room {
				t = t[len(t)-room:]
			}
			before = t + "\n" + before
			room -= len(t)
		}
		room = ctxBytes
		if benchBeforeOnly {
			room = 0
		}
		for j := i + 1; j < len(u) && room > 0; j++ {
			t := u[j].text
			if len(t) > room {
				t = t[:room]
			}
			after += "\n" + t
			room -= len(t)
		}
		u[i].index = before + u[i].text + after
	}
	return u
}

func TestBenchPassagesCtxBytes(t *testing.T) {
	var sets [][]corpus
	var names []string
	if os.Getenv("TIDE_BENCH_LOCOMO") != "" {
		sets, names = append(sets, locomoCorpora(t)), append(names, "locomo")
	}
	if os.Getenv("TIDE_BENCH_LME") != "" {
		sets, names = append(sets, lmeCorpora(t)), append(names, "lme")
	}
	for si, cs := range sets {
		for _, budget := range []int{6400, 24000} {
			for _, cb := range []int{100, 200, 400} {
				c := cb
				runAnswer(t, fmt.Sprintf("%s p800 ctx %dB", names[si], c), cs, budget, func(tr []string) []unit { return passageUnitsCtxBytes(tr, 800, c) }, nil, DefaultParams())
			}
		}
	}
}

var benchBeforeOnly bool

func runAnswerFused(t *testing.T, name string, cs []corpus, budget, maxBytes, ctxBytes int) {
	var hit, n int
	for _, c := range cs {
		var qs []qItem
		for _, q := range c.qs {
			if eligible(c, q) {
				qs = append(qs, q)
			}
		}
		if len(qs) == 0 {
			continue
		}
		us := passageUnitsCtxBytes(c.turns, maxBytes, ctxBytes)
		own := NewIndex(DefaultParams(), nil)
		ctx := NewIndex(DefaultParams(), nil)
		for i, u := range us {
			own.Add(Doc{Seq: uint64(i + 1), Text: u.text})
			ctx.Add(Doc{Seq: uint64(i + 1), Text: u.index})
		}
		for _, q := range qs {
			used := 0
			var view strings.Builder
			for _, h := range Fuse(60, own.Lexical(q.question, len(us)), ctx.Lexical(q.question, len(us))) {
				cost := benchToks(us[h.Doc].text)
				if used+cost > budget {
					continue
				}
				used += cost
				view.WriteString(strings.ToLower(us[h.Doc].text))
				view.WriteByte('\n')
			}
			n++
			if strings.Contains(view.String(), strings.ToLower(strings.TrimSpace(q.answer))) {
				hit++
			}
		}
	}
	t.Logf("%-30s budget %5d: answer in view %.2f%% (%d/%d)", name, budget, 100*float64(hit)/float64(n), hit, n)
}

func TestBenchPassagesFused(t *testing.T) {
	var sets [][]corpus
	var names []string
	if os.Getenv("TIDE_BENCH_LOCOMO") != "" {
		sets, names = append(sets, locomoCorpora(t)), append(names, "locomo")
	}
	if os.Getenv("TIDE_BENCH_LME") != "" {
		sets, names = append(sets, lmeCorpora(t)), append(names, "lme")
	}
	for si, cs := range sets {
		for _, budget := range []int{6400, 24000} {
			for _, cb := range []int{200, 400} {
				runAnswerFused(t, fmt.Sprintf("%s fused p800 + ctx %dB", names[si], cb), cs, budget, 800, cb)
			}
		}
	}
}

func TestBenchPassagesFusedBeforeOnly(t *testing.T) {
	benchBeforeOnly = true
	defer func() { benchBeforeOnly = false }()
	var sets [][]corpus
	var names []string
	if os.Getenv("TIDE_BENCH_LOCOMO") != "" {
		sets, names = append(sets, locomoCorpora(t)), append(names, "locomo")
	}
	if os.Getenv("TIDE_BENCH_LME") != "" {
		sets, names = append(sets, lmeCorpora(t)), append(names, "lme")
	}
	for si, cs := range sets {
		for _, budget := range []int{6400, 24000} {
			for _, cb := range []int{200, 400, 800} {
				runAnswerFused(t, fmt.Sprintf("%s fused before-only %dB", names[si], cb), cs, budget, 800, cb)
			}
		}
	}
}
