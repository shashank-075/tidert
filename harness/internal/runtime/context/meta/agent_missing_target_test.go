package meta_test

import (
	"context"
	"strings"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime/context/meta"
)

func TestAgentTool_TaskWithoutTargetNamesTheMissingAgent(t *testing.T) {
	m := &meta.MetaDispatcher{Agents: &fakeAgents{}, CoordinatorLookup: allowCoordinator, DelegateAllowedLookup: allowDelegate}
	for _, args := range []map[string]any{
		{"prompt": "Topic: Redis.", "wait": true},
		{"task": "Topic: Redis."},
	} {
		out := m.Dispatch(context.Background(), agentCall(args, "root1", "main"))
		if out.Status != "errored" || !strings.Contains(out.Error, "'agent' is required") {
			t.Errorf("%v: got %q, want the missing agent named", args, out.Error)
		}
	}
	out := m.Dispatch(context.Background(), agentCall(map[string]any{"run_id": "x#1", "wait": true}, "root1", "main"))
	if out.Status != "completed" {
		t.Errorf("waiting on a run must still work: %s", out.Error)
	}
}
