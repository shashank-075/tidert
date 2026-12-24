package hostwire

import (
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime/decision"
	"github.com/tidert/tidert/harness/internal/runtime/guard"
)

// decisionModel is where a decision model answers, as the server's config names it.
type decisionModel struct {
	// Use names the feature in the log.
	Use             string
	URL, Model, Env string
	// UserToken sends the user's token instead of the key.
	UserToken bool
	// AppNamespace goes in front of the app's name in what the gateway records.
	AppNamespace string
}

// open returns the client of the decision model, or nil when no URL is set. A missing key is reported, never guessed.
func (c decisionModel) open() *decision.SystemOne {
	url := strings.TrimSpace(c.URL)
	if url == "" {
		return nil
	}
	key := ""
	if c.Env != "" {
		key = os.Getenv(c.Env)
		if key == "" {
			slog.Warn(c.Use + ": the variable that decision.api_key_env names is empty; requests go without a key")
		}
	}
	slog.Info(c.Use+": decision model on", "url", url, "model", c.Model)
	return &decision.SystemOne{URL: url, APIKey: key, UserToken: c.UserToken, AppNamespace: c.AppNamespace, Role: strings.ReplaceAll(c.Use, " ", "_"), Model: c.Model, HTTP: &http.Client{Transport: decisionTransport}}
}

// decisionTransport keeps enough open connections for many calls at once: net/http keeps two per host by default, and
// the others would each pay for a new TLS handshake.
var decisionTransport = &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          256,
	MaxIdleConnsPerHost:   128,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: time.Second,
}

// newGuard builds the guard. Without a decision model it still answers: each guarded call follows its app's on_failure.
func newGuard(c decisionModel, timeout time.Duration) *guard.Guard {
	g := &guard.Guard{Timeout: timeout}
	if m := c.open(); m != nil {
		g.Model = m
	}
	return g
}
