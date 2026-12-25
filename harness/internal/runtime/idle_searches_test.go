package runtime

import (
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
)

func TestIdleSearches_CountsUntilAFoundToolIsRun(t *testing.T) {
	search := llm.ChatToolCall{Name: "context_builder.search_tools"}
	found := ToolOutcome{Parts: text(`{"hits":[{"name":"crm.void_invoice"}],"already_in_your_list":["crm.find_deal"]}`)}
	var s idleSearches

	s.step([]llm.ChatToolCall{search, search}, []ToolOutcome{found, found})
	s.step([]llm.ChatToolCall{{Name: "crm.find_deal"}, search}, []ToolOutcome{{}, found})
	if s.count != 3 {
		t.Fatalf("a tool the agent already had does not end the search: %d", s.count)
	}
	s.step([]llm.ChatToolCall{{Name: "context_builder.execute_tool", Arguments: map[string]any{"name": "crm.void_invoice"}}}, []ToolOutcome{{}})
	if s.count != 0 {
		t.Fatalf("running a found tool through execute_tool starts again: %d", s.count)
	}
	s.step([]llm.ChatToolCall{search}, []ToolOutcome{found})
	s.step([]llm.ChatToolCall{{Name: "crm__void_invoice"}, search}, []ToolOutcome{{}, found})
	if s.count != 1 {
		t.Fatalf("running it directly does too, and the search beside it counts: %d", s.count)
	}
}

func TestMaxIdleSearchesOf_TheAgentsSettingWins(t *testing.T) {
	rt := &schema.RuntimeBlock{ToolFocus: &schema.ToolFocus{MaxIdleSearches: 4}}
	if n := schema.MaxIdleSearchesOf(nil, nil); n != 0 {
		t.Fatalf("no limit by default, got %d", n)
	}
	if n := schema.MaxIdleSearchesOf(rt, &schema.Agent{ToolFocus: &schema.ToolFocus{}}); n != 4 {
		t.Fatalf("the app's setting, got %d", n)
	}
	if n := schema.MaxIdleSearchesOf(rt, &schema.Agent{ToolFocus: &schema.ToolFocus{MaxIdleSearches: 2}}); n != 2 {
		t.Fatalf("the agent's setting, got %d", n)
	}
}
