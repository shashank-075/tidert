package hostwire

import (
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/tidert/tidert/harness/internal/runtime/context/rerank"
)

// decisionReranker builds the optional decision model of tool search from the daemon config. It stays off unless
// tool_search.decision.enabled is true and a URL is set; a missing key is reported, never guessed.
// decisionSettings is the part of the daemon's tool_search.decision block the reranker needs.
type decisionSettings struct {
	Enabled         bool
	URL, Model, Env string
}

func decisionReranker(c decisionSettings) (*rerank.SystemOne, bool) {
	if !c.Enabled {
		return nil, false
	}
	url := strings.TrimSpace(c.URL)
	if url == "" {
		slog.Warn("tool search: tool_search.decision is enabled without a url; searches keep their own ranking")
		return nil, false
	}
	key := ""
	if c.Env != "" {
		key = os.Getenv(c.Env)
		if key == "" {
			slog.Warn("tool search: the decision model's key variable is empty; requests go without a key", "variable", c.Env)
		}
	}
	slog.Info("tool search: decision model on", "url", url, "model", c.Model)
	return &rerank.SystemOne{
		URL:    url,
		APIKey: key,
		Model:  c.Model,
		HTTP:   &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}},
	}, true
}
