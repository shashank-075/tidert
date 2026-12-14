package rag

import (
	"math"
	"sort"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const (
	bm25K1 = 1.2
	bm25B  = 0.75
)

// BM25 is an inverted index: a query reads only the postings of its own terms.
type BM25 struct {
	mu       sync.RWMutex
	docs     map[string]bm25Doc
	postings map[string]map[string]int
	total    int
}

type bm25Doc struct {
	terms  []string
	length int
}

type bm25Hit struct {
	ID    string
	Score float64
}

func NewBM25() *BM25 {
	return &BM25{docs: map[string]bm25Doc{}, postings: map[string]map[string]int{}}
}

func (b *BM25) Len() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.docs)
}

func (b *BM25) Add(id, text string) {
	toks := tokenize(text)
	tf := make(map[string]int, len(toks))
	for _, t := range toks {
		tf[t]++
	}
	terms := make([]string, 0, len(tf))
	for t := range tf {
		terms = append(terms, t)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.removeLocked(id)
	for t, n := range tf {
		p := b.postings[t]
		if p == nil {
			p = map[string]int{}
			b.postings[t] = p
		}
		p[id] = n
	}
	b.docs[id] = bm25Doc{terms: terms, length: len(toks)}
	b.total += len(toks)
}

func (b *BM25) Remove(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.removeLocked(id)
}

func (b *BM25) removeLocked(id string) {
	d, ok := b.docs[id]
	if !ok {
		return
	}
	for _, t := range d.terms {
		if p := b.postings[t]; p != nil {
			delete(p, id)
			if len(p) == 0 {
				delete(b.postings, t)
			}
		}
	}
	b.total -= d.length
	delete(b.docs, id)
}

func (b *BM25) Search(query string, topN int) []bm25Hit {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if len(b.docs) == 0 {
		return nil
	}
	n := float64(len(b.docs))
	avgdl := float64(b.total) / n
	if avgdl == 0 {
		avgdl = 1
	}
	scores := map[string]float64{}
	seen := map[string]bool{}
	for _, t := range tokenize(query) {
		if seen[t] {
			continue
		}
		seen[t] = true
		p := b.postings[t]
		if len(p) == 0 {
			continue
		}
		df := float64(len(p))
		idf := math.Log(1 + (n-df+0.5)/(df+0.5))
		for id, f := range p {
			denom := float64(f) + bm25K1*(1-bm25B+bm25B*float64(b.docs[id].length)/avgdl)
			scores[id] += idf * (float64(f) * (bm25K1 + 1)) / denom
		}
	}
	hits := make([]bm25Hit, 0, len(scores))
	for id, s := range scores {
		hits = append(hits, bm25Hit{ID: id, Score: s})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ID < hits[j].ID
	})
	if topN > 0 && len(hits) > topN {
		hits = hits[:topN]
	}
	return hits
}

// tokenize lowercases, removes accents, drops common English and French
// function words, and folds plurals, so "Refunds" matches "refund" and
// "été" matches "ete".
func tokenize(s string) []string {
	folded := make([]rune, 0, len(s))
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		if !unicode.Is(unicode.Mn, r) {
			folded = append(folded, r)
		}
	}
	words := strings.FieldsFunc(string(folded), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := words[:0]
	for _, w := range words {
		if stopWords[w] {
			continue
		}
		out = append(out, stem(w))
	}
	return out
}

func stem(w string) string {
	if len(w) <= 3 {
		return w
	}
	switch {
	case strings.HasSuffix(w, "ies") && !strings.HasSuffix(w, "eies") && !strings.HasSuffix(w, "aies"):
		return w[:len(w)-3] + "y"
	case strings.HasSuffix(w, "es") && !strings.HasSuffix(w, "aes") && !strings.HasSuffix(w, "ees") && !strings.HasSuffix(w, "oes"):
		return w[:len(w)-1]
	case strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "us") && !strings.HasSuffix(w, "ss"):
		return w[:len(w)-1]
	case strings.HasSuffix(w, "x") && (strings.HasSuffix(w, "aux") || strings.HasSuffix(w, "eux")):
		return w[:len(w)-1]
	}
	return w
}

var stopWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`a an and are as at be been but by can could did do does for from had has have
		he her his how i if in into is it its me my no not of on or our she so than that the their them then there
		these they this those to too us was we were what when where which who whom why will with would you your
		au aux avec ce ces cet cette dans de des du elle elles en est et etre eux il ils je la le les leur leurs
		lui ma mais me mes moi mon ne nos notre nous on ou par pas pour qu que qui sa se ses son sont sur ta te
		tes toi ton tu un une vos votre vous y`) {
		m[w] = true
	}
	return m
}()
