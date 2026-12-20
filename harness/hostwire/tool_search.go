package hostwire

import (
	"log/slog"

	"github.com/tidert/tidert/harness/internal/runtime/context/rerank"
)

// decisionReranker builds the optional decision model of tool search. It stays off unless tool_search.decision.enabled
// is true and a URL is set.
func decisionReranker(enabled bool, c decisionModel) (*rerank.SystemOne, bool) {
	if !enabled {
		return nil, false
	}
	m := c.open()
	if m == nil {
		slog.Warn("tool search: tool_search.decision is enabled without a url; searches keep their own ranking")
		return nil, false
	}
	return &rerank.SystemOne{Model: m}, true
}
