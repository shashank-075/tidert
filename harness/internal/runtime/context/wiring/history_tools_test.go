package wiring_test

import (
	"context"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/wiring"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
)

func TestBuildFor_HistoryToolsOnlyWhenEnabled(t *testing.T) {
	app := approvalBotApp()
	b := wiring.New(&staticActions{byApp: map[string][]policy.AvailableAction{"approval-bot": sampleUniverse()}})
	has := func(enabled bool) (search, read bool) {
		res, err := b.BuildFor(context.Background(), runtime.ContextRequest{App: app, Agent: &app.Definition.Agents[0], HistoryEnabled: enabled})
		if err != nil {
			t.Fatalf("BuildFor: %v", err)
		}
		for _, tl := range res.Tools {
			switch tl.Name {
			case "memory__search_history":
				search = true
			case "memory__read_history":
				read = true
			}
		}
		return
	}
	if s, r := has(false); s || r {
		t.Fatal("history tools offered while the setting is off")
	}
	if s, r := has(true); !s || !r {
		t.Fatalf("history tools missing while enabled: search=%v read=%v", s, r)
	}
}
