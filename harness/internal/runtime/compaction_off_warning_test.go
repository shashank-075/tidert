package runtime

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

type idleCompactor struct{ called int }

func (c *idleCompactor) CompactSession(context.Context, string, string, int) error {
	c.called++
	return nil
}

func TestAutoCompactionThatCannotRunSaysSoOncePerAppAndModel(t *testing.T) {
	var logs bytes.Buffer
	compactor := &idleCompactor{}
	e := &Engine{Logger: slog.New(slog.NewTextHandler(&logs, nil)), Compactor: compactor}
	agent := &schema.Agent{ID: "main", Brain: schema.Brain{Provider: "openai", Model: "warning-test/unlisted-model"}}
	snap := sessionstore.SessionSnapshot{AppID: "warning-test-app"}
	pol := autoCompactPolicy{on: true, threshold: 0.95, strategy: "summarize"}
	keep := 8

	for range 3 {
		if e.guardContextPressure(context.Background(), TurnInput{AppID: "warning-test-app", SessionID: "s1"}, agent, &snap, pol, &keep, new(int), 900_000, 0) {
			t.Fatal("nothing can be compacted without a known window")
		}
	}
	if compactor.called != 0 {
		t.Fatalf("the compactor ran %d times without a window", compactor.called)
	}
	out := logs.String()
	if n := strings.Count(out, "auto-compaction is on but cannot run"); n != 1 {
		t.Fatalf("want exactly one error for this app and model, got %d:\n%s", n, out)
	}
	if !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "warning-test/unlisted-model") || !strings.Contains(out, "context window is unknown") {
		t.Fatalf("the error names the model and the reason:\n%s", out)
	}
}
