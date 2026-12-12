package recall

import (
	"container/heap"
	"math"
	"sort"
	"strings"
	"sync"
	"unicode"
)

type Doc struct {
	Seq     uint64
	Part    int
	Time    int64
	Speaker string
	Text    string
}

type Hit struct {
	Doc   int
	Score float64
}

type Params struct {
	K1 float64
	B  float64
}

func DefaultParams() Params { return Params{K1: 1.2, B: 0.75} }

type posting struct {
	doc int32
	tf  uint16
}

type Index struct {
	mu       sync.RWMutex
	params   Params
	docs     []Doc
	lens     []int32
	total    int64
	postings map[string][]posting
	analyzer Analyzer
}

func NewIndex(p Params, a Analyzer) *Index {
	if p.K1 <= 0 {
		p.K1 = DefaultParams().K1
	}
	if p.B < 0 || p.B > 1 {
		p.B = DefaultParams().B
	}
	if a == nil {
		a = DefaultAnalyzer()
	}
	return &Index{params: p, postings: map[string][]posting{}, analyzer: a}
}

func (ix *Index) Len() int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return len(ix.docs)
}

func (ix *Index) Doc(i int) Doc {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.docs[i]
}

func (ix *Index) Add(docs ...Doc) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	for _, d := range docs {
		id := int32(len(ix.docs))
		ix.docs = append(ix.docs, d)
		terms := ix.analyzer.Terms(d.Speaker + " " + d.Text)
		tf := make(map[string]int, len(terms))
		for _, t := range terms {
			tf[t]++
		}
		for t, n := range tf {
			if n > math.MaxUint16 {
				n = math.MaxUint16
			}
			ix.postings[t] = append(ix.postings[t], posting{doc: id, tf: uint16(n)})
		}
		ix.lens = append(ix.lens, int32(len(terms)))
		ix.total += int64(len(terms))
	}
}

func (ix *Index) Lexical(query string, k int) []Hit {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	n := len(ix.docs)
	if n == 0 || k <= 0 {
		return nil
	}
	avg := float64(ix.total) / float64(n)
	if avg <= 0 {
		avg = 1
	}
	seen := map[string]struct{}{}
	acc := scorePool.Get().(*scoreBuf)
	defer scorePool.Put(acc)
	if cap(acc.scores) < n {
		acc.scores = make([]float64, n)
	}
	scores := acc.scores[:n]
	touched := acc.touched[:0]
	k1, b := ix.params.K1, ix.params.B
	for _, t := range ix.analyzer.Terms(query) {
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		plist := ix.postings[t]
		if len(plist) == 0 {
			continue
		}
		df := float64(len(plist))
		idf := math.Log(1 + (float64(n)-df+0.5)/(df+0.5))
		c0, c1 := k1*(1-b), k1*b/avg
		for _, p := range plist {
			f := float64(p.tf)
			if scores[p.doc] == 0 {
				touched = append(touched, p.doc)
			}
			scores[p.doc] += idf * f * (k1 + 1) / (f + c0 + c1*float64(ix.lens[p.doc]))
		}
	}
	out := topKSlice(scores, touched, k)
	for _, d := range touched {
		scores[d] = 0
	}
	acc.touched = touched
	return out
}

type scoreBuf struct {
	scores  []float64
	touched []int32
}

var scorePool = sync.Pool{New: func() any { return &scoreBuf{} }}

func topKSlice(scores []float64, touched []int32, k int) []Hit {
	h := make(hitHeap, 0, min(k, len(touched)))
	for _, d := range touched {
		s := scores[d]
		if s <= 0 {
			continue
		}
		if len(h) < k {
			heap.Push(&h, Hit{Doc: int(d), Score: s})
			continue
		}
		if s > h[0].Score || (s == h[0].Score && int(d) > h[0].Doc) {
			h[0] = Hit{Doc: int(d), Score: s}
			heap.Fix(&h, 0)
		}
	}
	out := []Hit(h)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Doc > out[j].Doc
	})
	return out
}

type hitHeap []Hit

func (h hitHeap) Len() int { return len(h) }
func (h hitHeap) Less(i, j int) bool {
	if h[i].Score != h[j].Score {
		return h[i].Score < h[j].Score
	}
	return h[i].Doc < h[j].Doc
}
func (h hitHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *hitHeap) Push(x any)   { *h = append(*h, x.(Hit)) }
func (h *hitHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

type Analyzer interface {
	Terms(text string) []string
}

type AnalyzerFunc func(string) []string

func (f AnalyzerFunc) Terms(s string) []string { return f(s) }

func DefaultAnalyzer() Analyzer { return AnalyzerFunc(Words) }

func Words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func Fuse(k float64, lists ...[]Hit) []Hit {
	if k <= 0 {
		k = 60
	}
	acc := map[int]float64{}
	for _, l := range lists {
		for rank, h := range l {
			acc[h.Doc] += 1 / (k + float64(rank))
		}
	}
	out := make([]Hit, 0, len(acc))
	for d, s := range acc {
		out = append(out, Hit{Doc: d, Score: s})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Doc > out[j].Doc
	})
	return out
}
