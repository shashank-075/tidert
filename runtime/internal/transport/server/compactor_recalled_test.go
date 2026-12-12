package server

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func TestCompactor_WithRecallTheRecapIsTheModelSummaryAlone(t *testing.T) {
	for _, recalled := range []bool{false, true} {
		bus := newCompactorTestBus(t)
		sid := fmt.Sprintf("recalled-%v", recalled)
		for i := 1; i <= 12; i++ {
			role, typ := "user", sessionstore.EventUserMessage
			if i%2 == 0 {
				role, typ = "assistant", sessionstore.EventAssistantMessage
			}
			if _, err := bus.AppendDurable(context.Background(), sessionstore.Event{Type: typ, SessionID: sid, AppID: "app1",
				Message: &sessionstore.MessagePayload{Role: role, Content: fmt.Sprintf("invoice INV-77%02d is paid. ", i) + strings.Repeat("the order ships on Tuesday from gate B. ", 50)}}); err != nil {
				t.Fatal(err)
			}
		}
		c := newContextCompactor(bus, appsWithBrain(), &fakeLLM{reply: "KEY FACTS: invoices were discussed."}, discardLog())
		c.recalled = recalled
		c.modelWindow = func(string) int { return 10_000 }
		if err := c.CompactSession(context.Background(), sid, "summarize", 2); err != nil {
			t.Fatal(err)
		}
		cc := mustSnap(t, bus, sid).ContextCompaction
		if cc == nil {
			t.Fatal("test setup: the compaction cut nothing")
		}
		appended := strings.Contains(cc.Summary, "ADDITIONAL FACTS")
		if appended == recalled {
			t.Fatalf("recall on=%v: facts appended to the recap=%v", recalled, appended)
		}
	}
}
