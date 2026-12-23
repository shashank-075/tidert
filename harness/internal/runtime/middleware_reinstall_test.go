package runtime_test

import (
	"context"
	"strings"
	"testing"

	dgruntime "github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
)

func TestAReinstalledAppRunsItsNewMiddleware(t *testing.T) {
	apps := &stubApps{app: mwApp("mw-up", []schema.MiddlewareEntry{{Name: "mask_secrets"}})}
	sess := newProjectingSessions("mw-up-sess")
	lc := &stubLLM{resp: &llm.ChatResponse{Content: "this is a very long answer"}}
	e := newEngine(t, apps, sess, lc)
	run := func() {
		t.Helper()
		if _, err := e.Run(context.Background(), dgruntime.TurnInput{AppID: "mw-up", SessionID: "mw-up-sess", UserID: "u"}); err != nil {
			t.Fatalf("Run: %v", err)
		}
	}

	seedUser(t, sess, "mw-up", "mw-up-sess", "hello")
	run()
	if got := finalAssistant(sess); strings.Contains(got, "[Response truncated]") {
		t.Fatalf("first version has no response_filter, got %q", got)
	}

	apps.mu.Lock()
	apps.app = mwApp("mw-up", []schema.MiddlewareEntry{{Name: "response_filter", Config: map[string]any{"max_length": 5}}})
	apps.mu.Unlock()
	seedUser(t, sess, "mw-up", "mw-up-sess", "again")
	run()
	if got := finalAssistant(sess); !strings.Contains(got, "[Response truncated]") {
		t.Fatalf("the reinstalled app's response_filter did not run, got %q", got)
	}
}
