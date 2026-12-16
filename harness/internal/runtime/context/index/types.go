package index

import (
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

type IndexedTool struct {
	FQN          string
	Module       string
	Action       string
	Description  string
	Params       []tool.ParamSpec
	RiskLevel    tool.RiskLevel
	Irreversible bool

	ToolPrompt string

	DiscoveryOnly bool

	Tags []string

	Aliases []string

	Permissions []string
}

type ToolIndex struct {
	Tools      map[string]*IndexedTool
	Categories map[string][]string

	synonyms *SynonymTable

	// words holds the keyword ranking's statistics (bm25.go), filled as tools are indexed.
	words keywordStats

	Semantic SemanticSearcher

	// Reranker, when set, lets a decision model reorder the first RerankCandidates results within RerankTimeout
	// (rerank.go). Nil by default: the operator turns it on.
	Reranker         Reranker
	RerankCandidates int
	RerankTimeout    time.Duration

	Focused bool
}

type SemanticSearcher interface {
	SearchVector(queryVec []float32, limit int) []SemanticHit

	EmbedQuery(query string) ([]float32, error)
}

type SemanticHit struct {
	FQN   string
	Score float32
}

func (i *ToolIndex) FQNList() []string {
	if i == nil || len(i.Tools) == 0 {
		return nil
	}
	out := make([]string, 0, len(i.Tools))
	for k := range i.Tools {
		out = append(out, k)
	}
	sortStrings(out)
	return out
}

func (i *ToolIndex) CategoryList() []string {
	if i == nil {
		return nil
	}
	out := make([]string, 0, len(i.Categories))
	for k := range i.Categories {
		out = append(out, k)
	}
	sortStrings(out)
	return out
}

func (i *ToolIndex) Get(fqn string) *IndexedTool {
	if i == nil {
		return nil
	}
	return i.Tools[fqn]
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j-1] > s[j]; j-- {
			s[j-1], s[j] = s[j], s[j-1]
		}
	}
}
