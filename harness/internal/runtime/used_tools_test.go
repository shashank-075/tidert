package runtime

import (
	"slices"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

func TestUsedTools_MostRecentFirstEachOnceWithoutDiscovery(t *testing.T) {
	calls := map[string]*sessionstore.ToolCallState{
		"1": {Name: "billing.list_invoices", StartedSeq: 1},
		"2": {Name: "context_builder.search_tools", StartedSeq: 2, Arguments: map[string]any{"query": "void"}},
		"3": {Name: "context_builder.execute_tool", StartedSeq: 3, Arguments: map[string]any{"name": "billing.void_invoice"}},
		"4": {Name: "billing__list_invoices", StartedSeq: 4},
		"5": {Name: "context_builder.execute_tool", StartedSeq: 5},
		"6": nil,
	}
	if got, want := usedTools(calls), []string{"billing.list_invoices", "billing.void_invoice"}; !slices.Equal(got, want) {
		t.Fatalf("used tools = %v, want %v", got, want)
	}
	if got := usedTools(nil); len(got) != 0 {
		t.Fatalf("a new conversation has used no tool, got %v", got)
	}
}
