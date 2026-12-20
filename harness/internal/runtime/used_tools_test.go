package runtime

import (
	"slices"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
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

// With add_used: at_compaction, a tool run in this stretch of the conversation is called through execute_tool and only
// joins the list where a compaction rewrites the prompt start anyway: the list, and the provider's cache, stay put.
func TestUsedToolsInList_AtCompactionKeepsTheListPutBetweenCompactions(t *testing.T) {
	calls := map[string]*sessionstore.ToolCallState{
		"1": {Name: "crm.find_deal", StartedSeq: 3},
		"2": {Name: "context_builder.execute_tool", Arguments: map[string]any{"name": "crm.void_invoice"}, StartedSeq: 10},
	}
	at := &schema.RuntimeBlock{ToolFocus: &schema.ToolFocus{AddUsed: schema.AddUsedAtCompaction}}
	snap := sessionstore.SessionSnapshot{ToolCalls: calls}
	if got := usedToolsInList(snap, nil, nil); len(got) != 2 || got[0] != "crm.void_invoice" {
		t.Fatalf("immediately, the default: %v", got)
	}
	if got := usedToolsInList(snap, at, nil); len(got) != 0 {
		t.Fatalf("no compaction yet, the list does not change: %v", got)
	}
	snap.ContextCompaction = &sessionstore.ContextCompactionState{CutoffSeq: 5}
	if got := usedToolsInList(snap, at, nil); len(got) != 1 || got[0] != "crm.find_deal" {
		t.Fatalf("only the tools run before the compaction: %v", got)
	}
	agentNow := &schema.Agent{ToolFocus: &schema.ToolFocus{AddUsed: schema.AddUsedImmediately}}
	if got := usedToolsInList(snap, at, agentNow); len(got) != 2 {
		t.Fatalf("the agent's own setting wins over the app's: %v", got)
	}
}

func TestPromotesFoundTools_OnlyWhenTheListMayChangeMidTurn(t *testing.T) {
	app := &appmgr.RuntimeApp{Definition: &schema.AppDefinition{Runtime: &schema.RuntimeBlock{}}}
	if !promotesFoundTools(app, nil) || !promotesFoundTools(nil, nil) {
		t.Fatal("by default a found tool joins the list at the next step")
	}
	app.Definition.Runtime.ToolFocus = &schema.ToolFocus{AddUsed: schema.AddUsedAtCompaction}
	if promotesFoundTools(app, nil) {
		t.Fatal("at_compaction keeps the list as it is for the whole turn")
	}
}
