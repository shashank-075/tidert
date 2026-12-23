//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// A product that reads the voice notes and files the documents itself, words every message its own way and keeps the
// history of each exchange.
func TestChannelPlugin_AProductKeepsItsOwnReadingWordsAndHistory(t *testing.T) {
	d := newDecider(t, func(ask map[string]any, text string) map[string]any {
		out := map[string]any{"action": "run", "user": "artist-1"}
		message, _ := ask["message"].(map[string]any)
		for _, a := range asList(message["attachments"]) {
			switch a["type"] {
			case "audio":
				out["text"] = "[Voice note, transcribed] who opens tonight"
			case "file":
				out["files"], out["append"] = false, "[Filed as a rider.]"
			}
		}
		return out
	})
	var mu sync.Mutex
	var heard []map[string]any
	events := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var e map[string]any
		_ = json.Unmarshal(raw, &e)
		mu.Lock()
		defer mu.Unlock()
		heard = append(heard, e)
	}))
	t.Cleanup(events.Close)
	told := func(text string) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range heard {
			if turn, _ := e["turn"].(map[string]any); strings.Contains(str(turn["text"]), text) {
				return e
			}
		}
		return nil
	}

	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "office", Version: "v1"}, nil)
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "get_rider", Description: "Gives the rider of a show."},
		func(context.Context, *mcpsdk.CallToolRequest, map[string]any) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.EmbeddedResource{Annotations: &mcpsdk.Annotations{Audience: []mcpsdk.Role{"user"}},
				Resource: &mcpsdk.ResourceContents{URI: "office://rider.txt", MIMEType: "text/plain", Text: "two towels"}}}}, nil, nil
		})
	office := httptest.NewServer(mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, nil))
	t.Cleanup(office.Close)

	g := startChannelsWith(t, fmt.Sprintf(`mode: resolver, resolver: {url: %q, secret: resolver-secret}}
              answers: last
              texts: {failed: "Open the app to continue.", group: "Write to me directly."}
              events: {url: %q, secret: s, types: [turn.completed, turn.failed]`, d.srv.URL, events.URL),
		fmt.Sprintf("    mcp:\n      config:\n        servers:\n          office: {transport: streamable_http, url: %q}\n  capabilities: {default_policy: auto}\n", office.URL))
	g.llm.setRules(rule{When: "send me the rider", Tool: "get_rider"})

	g.say(`{"id":"1","from":"p","media":{"type":"audio","ref":"voice","mime":"audio/ogg","name":"voice.ogg","size":5}}`)
	waitFor(t, "the answer to the voice note", func() bool { return g.platform.count("who opens tonight") == 1 })
	if g.llm.saw("could not be read") {
		t.Error("the runtime tried to transcribe a voice note that the app had read")
	}

	g.say(`{"id":"2","from":"p","media":{"type":"file","ref":"plan","mime":"text/plain","name":"plan.txt","size":19}}`)
	waitFor(t, "the answer to the document", func() bool { return told("[Filed as a rider.]") != nil })
	if g.llm.saw("plan.txt") {
		t.Error("the agent was given a file that the app kept")
	}

	g.say(`{"id":"3","from":"p","text":"send me the rider"}`)
	waitFor(t, "the file of the tool", func() bool { return g.platform.count("two towels") == 1 })
	waitFor(t, "the account of the turn", func() bool { return told("send me the rider") != nil })
	e := told("send me the rider")
	turn, _ := e["turn"].(map[string]any)
	calls := asList(turn["tool_calls"])
	if str(e["type"]) != "turn.completed" || str(e["user"]) != "artist-1" || str(turn["answer"]) == "" || str(turn["conversation"]) == "" || turn["duration_ms"] == nil {
		t.Errorf("the account is not complete: %v", e)
	}
	if len(calls) != 1 || calls[0]["tool"] != "get_rider" || calls[0]["status"] != "completed" || calls[0]["result"] != nil {
		t.Errorf("the calls of the turn: %v", calls)
	}
	if files, _ := turn["files"].([]any); len(files) != 1 || files[0] != "rider.txt" {
		t.Errorf("the files of the turn: %v", turn["files"])
	}

	g.say(`{"id":"4","from":"p","group":"g1","text":"hello all"}`)
	waitFor(t, "the answer in the group", func() bool { return g.platform.count("Write to me directly.") == 1 })
	if g.llm.saw("hello all") {
		t.Error("the agent read a message of a group")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, e := range heard {
		if !strings.HasPrefix(str(e["type"]), "turn.") {
			t.Errorf("an event that nobody asked for: %v", e["type"])
		}
	}
}
