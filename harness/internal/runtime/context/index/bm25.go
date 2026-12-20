package index

import (
	"math"
	"slices"
	"strings"
)

// Field weights of the keyword ranking. A word of the tool's name says far more about what the tool does than a word
// of its description, and a parameter name says least.
const (
	weightName        = 3.0
	weightAlias       = 3.0
	weightTag         = 2.0
	weightDescription = 1.0
	weightParam       = 0.5

	// bm25K1 and bm25B are the usual BM25 constants: how fast repeated matches stop adding, and how much a long
	// description is discounted.
	bm25K1 = 1.2
	bm25B  = 0.75

	// synonymWeight discounts a match found through a synonym rather than the word the agent wrote.
	synonymWeight = 0.8
)

// keywordStats is an inverted index: for each stemmed word, the tools that hold it with the weight of the field it
// came from. A word is stored once however many tools use it, and an index exists per distinct toolset, so its size
// matters: 327 tools take about a fifth of what per-tool word maps and prefix tables took.
type keywordStats struct {
	fqns     []string
	lengths  []float32 // weighted length of each tool, to discount long descriptions
	postings map[string][]posting
	total    float64
}

type posting struct {
	doc    int32
	weight float32
}

func (i *ToolIndex) addKeywordDoc(it *IndexedTool) {
	k := &i.words
	if k.postings == nil {
		k.postings = make(map[string][]posting)
	}
	if slices.Contains(k.fqns, it.FQN) {
		return
	}
	terms := make(map[string]float32)
	length := float32(0)
	add := func(text string, weight float32) {
		for _, w := range tokenizeWithCamel(text) {
			w = stem(w)
			old, seen := terms[w]
			if !seen {
				length += weight
			}
			terms[w] = max(old, weight)
		}
	}
	add(it.Action, weightName)
	for _, a := range it.Aliases {
		add(a, weightAlias)
	}
	for _, t := range it.Tags {
		add(t, weightTag)
	}
	add(it.Description, weightDescription)
	for _, p := range it.Params {
		add(p.Name, weightParam)
	}
	doc := int32(len(k.fqns))
	k.fqns = append(k.fqns, it.FQN)
	k.lengths = append(k.lengths, length)
	k.total += float64(length)
	for w, weight := range terms {
		k.postings[w] = append(k.postings[w], posting{doc: doc, weight: weight})
	}
}

// keywordScores ranks every tool against the query words with BM25: a rare word that appears in a tool's name counts
// most, a common word that appears only in a long description counts least.
func (i *ToolIndex) keywordScores(words []string) map[string]float64 {
	k := &i.words
	n := float64(len(k.fqns))
	if n == 0 || len(words) == 0 {
		return nil
	}
	avg := k.total / n
	if avg <= 0 {
		avg = 1
	}
	weights := make(map[string]float64, len(words)*2)
	for _, raw := range words {
		for _, v := range i.synonyms.Expand(raw) {
			w := 1.0
			if v != raw {
				w = synonymWeight
			}
			s := stem(v)
			weights[s] = max(weights[s], w)
		}
	}
	scores := make(map[string]float64)
	for term, qw := range weights {
		list := k.postings[term]
		if len(list) == 0 {
			continue
		}
		df := float64(len(list))
		idf := math.Log(1 + (n-df+0.5)/(df+0.5))
		for _, p := range list {
			tf := float64(p.weight)
			norm := tf * (bm25K1 + 1) / (tf + bm25K1*(1-bm25B+bm25B*float64(k.lengths[p.doc])/avg))
			scores[k.fqns[p.doc]] += qw * idf * norm
		}
	}
	return scores
}

// prefixMatch counts the query words that start a word of the tool's name, module or aliases.
func prefixMatch(t *IndexedTool, words []string) (hits int, first string) {
	names := tokenizeWithCamel(t.Action + " " + t.Module + " " + strings.Join(t.Aliases, " "))
	for _, w := range words {
		if slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, w) }) {
			hits++
			if first == "" {
				first = w
			}
		}
	}
	return hits, first
}

// stem folds the common English endings so "invoices", "invoicing" and "invoiced" meet "invoice". It is deliberately
// light: a wrong fold costs more than a missed one.
func stem(w string) string {
	for _, suf := range []string{"ings", "ing", "ies", "es", "ed", "s"} {
		if len(w)-len(suf) >= 3 && len(w) > len(suf) && w[len(w)-len(suf):] == suf {
			base := w[:len(w)-len(suf)]
			if suf == "ies" {
				return base + "y"
			}
			if suf == "es" && !endsWithSibilant(base) {
				return w[:len(w)-1]
			}
			return base
		}
	}
	return w
}

func endsWithSibilant(s string) bool {
	if len(s) == 0 {
		return false
	}
	switch s[len(s)-1] {
	case 's', 'x', 'z':
		return true
	case 'h':
		return len(s) > 1 && (s[len(s)-2] == 'c' || s[len(s)-2] == 's')
	}
	return false
}
