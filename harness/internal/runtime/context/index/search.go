package index

import (
	"context"
	"math"
	"sort"
	"strings"
)

type SearchResult struct {
	Tool  *IndexedTool
	Score int
	Match string
	raw   float64
}

const (
	// scoreExact puts a tool the query names exactly ("create_automation_rule", "mcp.create_automation_rule") first.
	scoreExact = 100
	// scoreSemantic scales a cosine similarity (0..1) to the integer score the agent sees.
	scoreSemantic = 100
	// scoreKeyword scales a BM25 score to the integer score the agent sees.
	scoreKeyword = 10
	// scorePrefix is the small credit a word that only starts a tool word gets, for typos and stems the keyword
	// ranking does not fold; it counts only for tools nothing else matched.
	scorePrefix = 1
)

// KeywordTiebreak is how many points, of the 100 a semantic score is worth, the best keyword match may add. Chosen
// on one half of 162 labelled agent searches (8 was best there) and checked on the other half: first place 58.5% to
// 61.0%, first four 74.4% to 81.7%, against meaning alone.
var KeywordTiebreak = 8.0

// Search ranks the tools for a query. With a semantic searcher the meaning of the query decides the order, measured
// on real agent searches as the most accurate signal; keywords then only break ties. Without one, or when the
// embedding call fails, BM25 over the tool's name, aliases, tags, description and parameter names decides. A tool the
// query names exactly always comes first.
func (i *ToolIndex) Search(query string, limit int) []SearchResult {
	res, _ := i.SearchWithInfo(context.Background(), query, limit)
	return res
}

// SearchWithInfo is Search, and says how the results were ranked. The decision model gets ctx: the turn it searches for,
// with its user's token.
func (i *ToolIndex) SearchWithInfo(ctx context.Context, query string, limit int) ([]SearchResult, SearchInfo) {
	var info SearchInfo
	if i == nil || strings.TrimSpace(query) == "" {
		return nil, info
	}
	words := tokenizeWithCamel(query)
	if len(words) == 0 {
		return nil, info
	}

	scores := make(map[string]float64, 32)
	match := make(map[string]string)

	semantic := false
	if i.Semantic != nil {
		if qVec, err := i.Semantic.EmbedQuery(query); err == nil && len(qVec) > 0 {
			for _, h := range i.Semantic.SearchVector(qVec, 0) {
				if h.Score <= 0 || i.Tools[h.FQN] == nil {
					continue
				}
				semantic = true
				scores[h.FQN] = float64(h.Score) * scoreSemantic
				match[h.FQN] = "semantic"
			}
		}
	}

	keyword := i.keywordScores(words)
	info.Ranking = "keyword"
	if semantic {
		info.Ranking = "semantic"
		top := 0.0
		for _, s := range keyword {
			top = math.Max(top, s)
		}
		for fqn, s := range keyword {
			if _, ok := scores[fqn]; ok && top > 0 {
				scores[fqn] += KeywordTiebreak * s / top
			}
		}
	} else {
		for fqn, s := range keyword {
			scores[fqn] = s * scoreKeyword
			match[fqn] = "keyword"
		}
		if len(scores) == 0 {
			for fqn, t := range i.Tools {
				if t == nil {
					continue
				}
				if hits, w := prefixMatch(t, words); hits > 0 {
					scores[fqn] = float64(hits) * scorePrefix
					match[fqn] = w + "*"
				}
			}
		}
	}

	lower := strings.ToLower(strings.TrimSpace(query))
	for fqn, t := range i.Tools {
		if t != nil && namesTool(lower, t) {
			scores[fqn] += scoreExact
			match[fqn] = "exact"
		}
	}

	if len(scores) == 0 {
		return nil, info
	}
	out := make([]SearchResult, 0, len(scores))
	for fqn, s := range scores {
		t := i.Tools[fqn]
		if t == nil {
			continue
		}
		out = append(out, SearchResult{Tool: t, Score: int(math.Round(s)), Match: match[fqn], raw: s})
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].raw != out[b].raw {
			return out[a].raw > out[b].raw
		}
		return out[a].Tool.FQN < out[b].Tool.FQN
	})
	out = i.rerank(ctx, query, out, &info)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, info
}

// NamesTool reports whether the query names one of the tools.
func (i *ToolIndex) NamesTool(query string) bool {
	if i == nil {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(query))
	for _, t := range i.Tools {
		if t != nil && namesTool(lower, t) {
			return true
		}
	}
	return false
}

// namesTool reports whether the query is, or contains as a whole word, the tool's full name or its action name. A
// one-word action ("search") must be the whole query: as a word inside a sentence it says nothing.
func namesTool(query string, t *IndexedTool) bool {
	fqn := strings.ToLower(t.FQN)
	action := strings.ToLower(t.Action)
	if query == fqn || query == action {
		return true
	}
	if strings.Contains(fqn, ".") && containsWord(query, fqn) {
		return true
	}
	return strings.ContainsAny(action, "_-.") && containsWord(query, action)
}

func containsWord(s, word string) bool {
	for from := 0; ; {
		i := strings.Index(s[from:], word)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(word)
		if (start == 0 || !isWordByte(s[start-1])) && (end == len(s) || !isWordByte(s[end])) {
			return true
		}
		from = start + 1
	}
}

func isWordByte(b byte) bool {
	return b == '_' || b == '-' || b == '.' || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}
