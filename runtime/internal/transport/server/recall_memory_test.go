package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func TestRecallMemory_FollowsTheLogAndFindsWhatACompactionTookOutOfView(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "recall-memory"
	ctx := context.Background()
	add := func(typ sessionstore.EventType, ev sessionstore.Event) {
		ev.Type, ev.SessionID, ev.AppID = typ, sid, "app1"
		if _, err := bus.AppendDurable(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	add(sessionstore.EventUserMessage, sessionstore.Event{Message: &sessionstore.MessagePayload{Role: "user", Content: "Our insurer is Valmont Mutual, policy VM-55102."}})
	add(sessionstore.EventToolCall, sessionstore.Event{Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "read", Status: "pending"}})
	add(sessionstore.EventToolResult, sessionstore.Event{Tool: &sessionstore.ToolPayload{CallID: "c1", Status: "completed", Output: "Claim CL-8812 refunded 2,140 EUR on 2027-02-03"}})
	seedWithApp(t, bus, sid, "app1", 12)

	c := newContextCompactor(bus, appsWithBrain(), &fakeLLM{reply: "SUMMARY"}, discardLog())
	if err := c.CompactSession(ctx, sid, "summarize", 2); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}

	d := &Daemon{sessionStore: bus, logger: discardLog()}
	d.recall = newRecallService(bus, sessionstore.Paths{}, discardLog())
	d.followRecall()

	if _, ready := d.recall.search(sid, "insurer policy", 3); ready {
		t.Fatal("a cold session must answer not-ready and be built in the background")
	}
	waitReady := func() []string {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if hits, ready := d.recall.search(sid, "insurer policy", 3); ready {
				var out []string
				for _, h := range hits {
					out = append(out, h.Text)
				}
				return out
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the memory was never built")
		return nil
	}
	if got := waitReady(); len(got) == 0 || !strings.Contains(got[0], "VM-55102") {
		t.Fatalf("the first message, out of view after compaction, was not found first: %q", got)
	}
	if hits, _ := d.recall.search(sid, "claim refunded", 3); len(hits) == 0 || !strings.Contains(hits[0].Text, "2,140 EUR") {
		t.Fatalf("the tool result was not found: %+v", hits)
	}

	add(sessionstore.EventUserMessage, sessionstore.Event{Message: &sessionstore.MessagePayload{Role: "user", Content: "The audit is moved to the Grenoble office."}})
	deadline := time.Now().Add(5 * time.Second)
	for {
		if hits, _ := d.recall.search(sid, "audit Grenoble", 3); len(hits) > 0 && strings.Contains(hits[0].Text, "Grenoble") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a message written after the build never reached the memory")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
