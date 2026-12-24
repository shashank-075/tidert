package runtime_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
)

// A provider reads a prompt from its cache up to the first difference with a prompt it has already seen. What the host app
// says about each message changes every time: ahead of the conversation, it made the provider read all of it again.
func TestPromptCache_WhatChangesAtEachMessageLeavesTheConversationInTheCache(t *testing.T) {
	sid := "sess-cache-prefix"
	sess := newProjectingSessions(sid)
	seedLongConversation(t, sess, sid, 10, "ok")
	lc := &recallLLM{ceilingLLM: ceilingLLM{lastAsk: "?"}}
	e := newEngine(t, &stubApps{app: realDispatchApp()}, sess, lc)
	e.ModelWindowLookup = func(string) int { return 200_000 }
	for n := range 3 {
		addUser(t, sess, sid, fmt.Sprintf("question %d", n))
		in := runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u",
			ClientContext: map[string]any{"situation": fmt.Sprintf("situation %d", n)}}
		if _, err := e.Run(context.Background(), in); err != nil {
			t.Fatal(err)
		}
	}
	if len(lc.requests) != 3 {
		t.Fatalf("%d calls, want 3", len(lc.requests))
	}
	for n, req := range lc.requests {
		ask, said := -1, -1
		for i, m := range req {
			if strings.Contains(m, fmt.Sprintf("question %d", n)) {
				ask = i
			}
			if strings.Contains(m, "situation ") {
				if said >= 0 {
					t.Fatalf("call %d carries the context of more than one message", n)
				}
				said = i
				if !strings.Contains(m, fmt.Sprintf("situation %d", n)) {
					t.Fatalf("call %d carries the context of another message: %.200q", n, m)
				}
			}
		}
		if said < 0 || said != ask {
			t.Fatalf("call %d: the context is in message %d and the question in message %d; it belongs with the question", n, said, ask)
		}
		if n == 0 {
			continue
		}
		prev := lc.requests[n-1]
		for i := range prev {
			if strings.Contains(prev[i], "situation ") {
				break
			}
			if prev[i] != req[i] {
				t.Fatalf("call %d changed message %d, ahead of the conversation:\nbefore: %.200q\nafter:  %.200q", n, i, prev[i], req[i])
			}
		}
	}
}
