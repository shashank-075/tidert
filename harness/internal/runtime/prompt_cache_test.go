package runtime_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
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

type pictureMaker struct{ prompt string }

func (p *pictureMaker) GenerateImage(_ context.Context, _, prompt, _ string) ([]llm.ContentPart, error) {
	p.prompt = prompt
	return []llm.ContentPart{{Type: llm.ContentTypeImage, Mime: "image/png", Data: []byte("png")}}, nil
}

func (p *pictureMaker) GenerateVideo(context.Context, string, string, string) ([]llm.ContentPart, error) {
	return nil, nil
}

func TestPromptCache_APictureIsMadeFromTheUsersWordsAlone(t *testing.T) {
	app := realDispatchApp()
	app.Definition.Agents[0].Brain.Kind = "image"
	sid := "sess-picture"
	sess := newProjectingSessions(sid)
	addUser(t, sess, sid, "a red boat")
	e := newEngine(t, &stubApps{app: app}, sess, &recallLLM{ceilingLLM: ceilingLLM{lastAsk: "?"}})
	made := &pictureMaker{}
	e.MediaGen = made
	if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u",
		ClientContext: map[string]any{"situation": "the user is on the tours page"}}); err != nil {
		t.Fatal(err)
	}
	if made.prompt != "a red boat" {
		t.Fatalf("the picture was asked with %q", made.prompt)
	}
}

func TestPromptCache_AFilterOnTheUsersWordsIgnoresTheAppsContext(t *testing.T) {
	app := mwApp("mw-ctx", []schema.MiddlewareEntry{{Name: "content_filter", Config: map[string]any{
		"block_patterns": []any{"forbidden"}, "rejection_message": "BLOCKED BY MW"}}})
	sid := "mw-ctx-sess"
	sess := newProjectingSessions(sid)
	seedUser(t, sess, "mw-ctx", sid, "hello")
	lc := &recallLLM{ceilingLLM: ceilingLLM{lastAsk: "?"}}
	e := newEngine(t, &stubApps{app: app}, sess, lc)
	if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "mw-ctx", SessionID: sid, UserID: "u",
		ClientContext: map[string]any{"page": "forbidden zone"}}); err != nil {
		t.Fatal(err)
	}
	if got := finalAssistant(sess); got == "BLOCKED BY MW" || len(lc.requests) != 1 {
		t.Fatalf("a message the user wrote without the word was refused for what the app said: %q, %d calls", got, len(lc.requests))
	}
}
