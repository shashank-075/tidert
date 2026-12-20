package meta_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/meta"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

type fakeLog []sessionstore.Message

func (f fakeLog) Transcript(string) ([]sessionstore.Message, error) { return f, nil }

func monthsOfConversation() fakeLog {
	var log fakeLog
	seq := uint64(0)
	add := func(role, text string) {
		seq++
		log = append(log, sessionstore.Message{Seq: seq, Role: role, Content: text,
			Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: text}}})
	}
	add("user", "Our supplier for the packaging is Halden Paper, contract number CT-2290, renewal every March.")
	add("assistant", "Noted: Halden Paper, contract CT-2290, renews in March.")
	for i := 0; i < 3000; i++ {
		add("user", fmt.Sprintf("Daily update %d: orders shipped, nothing special.", i))
		add("assistant", fmt.Sprintf("Thanks, logged update %d.", i))
	}
	seq++
	log = append(log, sessionstore.Message{Seq: seq, Role: "tool", Parts: []sessionstore.MessagePart{{
		Type: sessionstore.PartTypeToolResult,
		ToolResult: &sessionstore.ToolResultSpec{ToolCallID: "c1", Parts: []sessionstore.MessagePart{
			{Type: sessionstore.PartTypeText, Text: "Invoice INV-4471 from Halden Paper: 12,480 EUR, due 2027-01-15."},
		}},
	}}})
	add("user", "Which supplier do we use for packaging, and what is the contract number?")
	return log
}

func historyDispatcher(log fakeLog) *meta.MetaDispatcher {
	return &meta.MetaDispatcher{History: &meta.HistoryRecall{Reader: log, MaxHits: 8, SnippetSize: 320, ReadChars: 4000}}
}

func callHistory(d *meta.MetaDispatcher, name string, args map[string]any) runtime.ToolOutcome {
	return d.Dispatch(context.Background(), runtime.ToolInvocation{Name: name, SessionID: "s", Args: args})
}

func outcomeText(o runtime.ToolOutcome) string {
	var b strings.Builder
	for _, p := range o.Parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

func TestHistory_AFactFromTheFirstDayIsFoundAfterMonths(t *testing.T) {
	d := historyDispatcher(monthsOfConversation())
	out := callHistory(d, "search_history", map[string]any{"query": "packaging supplier contract"})
	if out.Status != "completed" {
		t.Fatalf("search failed: %s", out.Error)
	}
	text := outcomeText(out)
	if !strings.Contains(text, "CT-2290") || !strings.Contains(text, `"seq":1`) {
		t.Fatalf("the first-day fact was not found:\n%s", text)
	}
}

func TestHistory_AToolResultIsSearchable(t *testing.T) {
	d := historyDispatcher(monthsOfConversation())
	text := outcomeText(callHistory(d, "memory.search_history", map[string]any{"query": "INV-4471"}))
	if !strings.Contains(text, "12,480 EUR") {
		t.Fatalf("a tool result was not searched:\n%s", text)
	}
}

func TestHistory_ReadReturnsTheMessagesInFullWithinTheSizeLimit(t *testing.T) {
	d := historyDispatcher(monthsOfConversation())
	one := outcomeText(callHistory(d, "read_history", map[string]any{"seq": float64(1)}))
	if !strings.Contains(one, "Halden Paper, contract number CT-2290, renewal every March") {
		t.Fatalf("read_history did not return the message:\n%s", one)
	}
	many := outcomeText(callHistory(d, "read_history", map[string]any{"from_seq": float64(1), "to_seq": float64(5000)}))
	if len(many) > 4000+200 {
		t.Fatalf("read_history returned %d chars, above its limit", len(many))
	}
	if !strings.Contains(many, "call read_history again with from_seq=") {
		t.Fatalf("a cut read must say where to continue:\n%s", many[len(many)-300:])
	}
}

func TestHistory_ResultsAreCapped(t *testing.T) {
	d := historyDispatcher(monthsOfConversation())
	text := outcomeText(callHistory(d, "search_history", map[string]any{"query": "orders shipped", "limit": float64(500)}))
	if n := strings.Count(text, `"seq":`); n != 8 {
		t.Fatalf("got %d results, want the configured maximum of 8", n)
	}
}

func TestHistory_OffWhenNotWired(t *testing.T) {
	d := &meta.MetaDispatcher{}
	if out := callHistory(d, "search_history", map[string]any{"query": "x"}); out.Status != "errored" {
		t.Fatalf("search_history must refuse when history recall is not enabled, got %q", out.Status)
	}
}

func TestHistory_TheNameTheModelSendsReachesTheTool(t *testing.T) {
	d := historyDispatcher(monthsOfConversation())
	if out := callHistory(d, "memory__search_history", map[string]any{"query": "CT-2290"}); out.Status != "completed" {
		t.Fatalf("memory__search_history did not reach the tool: %s", out.Error)
	}
}

func TestHistory_ALongToolResultIsReadToItsEnd(t *testing.T) {
	var body strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&body, "row %05d ", i)
	}
	full := strings.TrimSpace(body.String())
	d := historyDispatcher(fakeLog{{Seq: 7, Role: "tool", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeToolResult, ToolResult: &sessionstore.ToolResultSpec{
		ToolCallID: "A", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: full}}}}}}})
	var got strings.Builder
	args := map[string]any{"seq": float64(7)}
	for range 20 {
		out := outcomeText(callHistory(d, "read_history", args))
		if len(out) > 4000+300 {
			t.Fatalf("one read returned %d characters, above its limit", len(out))
		}
		body := out[strings.Index(out, "]\n")+2:]
		next := strings.LastIndex(body, "\n\n(seq 7 goes on: call read_history with seq=7 and offset=")
		if next < 0 {
			got.WriteString(body)
			break
		}
		got.WriteString(body[:next])
		var offset int
		fmt.Sscanf(body[next:], "\n\n(seq 7 goes on: call read_history with seq=7 and offset=%d", &offset)
		args = map[string]any{"seq": float64(7), "offset": float64(offset)}
	}
	if got.String() != full {
		t.Fatalf("the result read in pieces is not the whole result: %d of %d characters", got.Len(), len(full))
	}
}
