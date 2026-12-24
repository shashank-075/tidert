package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const libraryApp = `schema_version: 1
app: { app_id: library-desk, name: Library, version: "0.1.0", description: "The desk of a library.", author: "test" }
runtime:
  mode: conversation
  tool_injection: focused
  tool_focus: { core: [find_item], budget: 1200 }
agents:
  - id: main
    role: worker
    brain: { provider: openai, backend: openai_compat, model: some-model, config: { api_key: k, base_url: "%s/v1" } }
    modules: [mcp]
    system_prompt: You run the desk.
tools:
  modules:
    mcp: { config: { servers: { library: { transport: streamable_http, url: "%s" } } } }
  capabilities:
    default_policy: auto
    approve:
      - { module: mcp, tools: [discard_item] }
`

type libraryHost struct {
	lent, discarded atomic.Int32
	url             string
}

func startLibrary(t *testing.T) *libraryHost {
	t.Helper()
	h := &libraryHost{}
	type args struct {
		Item string `json:"item"`
		Days int    `json:"days,omitempty"`
	}
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "library", Version: "1"}, nil)
	add := func(name, desc string, n *atomic.Int32, groups ...any) {
		mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: name, Description: desc, Meta: mcpsdk.Meta{"runtime/groups": groups}},
			func(context.Context, *mcpsdk.CallToolRequest, args) (*mcpsdk.CallToolResult, any, error) {
				if n != nil {
					n.Add(1)
				}
				return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "done"}}}, nil, nil
			})
	}
	add("find_item", "Finds an item.", nil)
	add("lend_item", "Lends an item to a member.", &h.lent, "loans")
	add("renew_loan", "Renews a loan.", nil, "loans")
	add("discard_item", "Throws a damaged item away for good.", &h.discarded, "stock")
	for i := range 56 {
		add(fmt.Sprintf("shelf_job_%02d", i), "A job on shelf "+fmt.Sprint(i)+". "+strings.Repeat("Long explanation. ", 12), nil, "shelves")
	}
	ts := httptest.NewServer(mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, &mcpsdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	t.Cleanup(ts.Close)
	h.url = ts.URL
	return h
}

type scriptedModel struct {
	mu    sync.Mutex
	asked []map[string]any
	plays []string
	url   string
}

func startScriptedModel(t *testing.T) *scriptedModel {
	t.Helper()
	m := &scriptedModel{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		delta := `{"role":"assistant","content":"ok"}`
		m.mu.Lock()
		if tools, _ := body["tools"].([]any); len(tools) > 0 {
			m.asked = append(m.asked, body)
			if len(m.plays) > 0 {
				delta, m.plays = m.plays[0], m.plays[1:]
			}
		}
		m.mu.Unlock()
		reason := "stop"
		if strings.Contains(delta, "tool_calls") {
			reason = "tool_calls"
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", delta, reason)
	}))
	t.Cleanup(ts.Close)
	m.url = ts.URL
	return m
}

func (m *scriptedModel) play(name string, args map[string]any) {
	raw, _ := json.Marshal(args)
	call, _ := json.Marshal(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
		"index": 0, "id": "call_" + fmt.Sprint(time.Now().UnixNano()), "type": "function", "function": map[string]any{"name": name, "arguments": string(raw)},
	}}})
	m.mu.Lock()
	m.plays = append(m.plays, string(call))
	m.mu.Unlock()
}

func (m *scriptedModel) last(t *testing.T) map[string]any {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.asked) == 0 {
		t.Fatal("the model was not asked")
	}
	return m.asked[len(m.asked)-1]
}

func (m *scriptedModel) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.asked)
}

func toolNames(body map[string]any) []string {
	var out []string
	for _, x := range body["tools"].([]any) {
		out = append(out, x.(map[string]any)["function"].(map[string]any)["name"].(string))
	}
	return out
}

func TestToolFocus_TheHostChoosesWhatTheModelSees(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a daemon")
	}
	library, model := startLibrary(t), startScriptedModel(t)
	x := startDesk(t, t.TempDir(), model, map[string]string{"app.yaml": fmt.Sprintf(libraryApp, model.url, library.url)})
	turn := x.turn
	has := slices.Contains[[]string]

	core := turn(map[string]any{"content": "hello"})
	if len(core) != 3 || !has(core, "find_item") || !has(core, "context_builder__search_tools") || !has(core, "context_builder__execute_tool") {
		t.Fatalf("without a focus, only the core and the search: %v", core)
	}

	desk := turn(map[string]any{"content": "a", "focus": map[string]any{"required": []string{"loans"}}, "client_context": map[string]any{
		"screen": "The loans of member 42", "user_rules": []any{map[string]any{"name": "titles", "content": "No member name in a title"}},
	}})
	if want := append(slices.Clone(core), "lend_item", "renew_loan"); !slices.Equal(desk, want) {
		t.Fatalf("got %v, want %v", desk, want)
	}
	if raw, _ := json.Marshal(model.last(t)["messages"]); !bytes.Contains(raw, []byte("The loans of member 42")) {
		t.Fatal("the model does not read what is on the host's screen")
	} else if !bytes.Contains(raw, []byte("No member name in a title")) {
		t.Fatal("the model does not read a key the app chose")
	}
	if again := turn(map[string]any{"content": "b"}); !slices.Equal(again, desk) {
		t.Fatalf("the focus lasts until the host changes it: %v", again)
	}

	stock := turn(map[string]any{"content": "c", "focus": map[string]any{"required": []string{"discard_item"}, "preferred": []string{"shelves"}}})
	if !slices.Equal(stock[:3], core) || !has(stock, "discard_item") || has(stock, "lend_item") || len(stock) < 6 || len(stock) > 20 {
		t.Fatalf("the required one, then preferred ones within the budget: %d %v", len(stock), stock)
	}
	if empty := turn(map[string]any{"content": "d", "focus": map[string]any{}}); !slices.Equal(empty, core) {
		t.Fatalf("an empty focus clears it: %v", empty)
	}

	model.play("context_builder__search_tools", map[string]any{"query": "lend an item to a member"})
	model.play("context_builder__execute_tool", map[string]any{"name": "mcp_library.lend_item", "params": map[string]any{"item": "Dune", "days": "14"}})
	turn(map[string]any{"content": "lend Dune"})
	if raw, _ := json.Marshal(model.last(t)["messages"]); !bytes.Contains(raw, []byte("lend_item")) || !bytes.Contains(raw, []byte(`\"parameters\"`)) && !bytes.Contains(raw, []byte(`parameters`)) {
		t.Fatalf("the search shows how to call what it found: %s", raw)
	}
	if n := library.lent.Load(); n != 1 {
		t.Fatalf("a tool that was not loaded is found and run, once: %d", n)
	}

	model.play("context_builder__execute_tool", map[string]any{"name": "mcp_library.discard_item", "params": map[string]any{"item": "Dune"}})
	x.say(map[string]any{"content": "throw it away"})
	pending := ""
	for until := time.Now().Add(20 * time.Second); pending == ""; time.Sleep(20 * time.Millisecond) {
		st, err := x.d.SessionStore().State(x.sid)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range st.Snapshot().Approvals {
			if a.Status == "pending" {
				pending = a.ID
			}
		}
		if time.Now().After(until) {
			t.Fatalf("a tool run through the search asks for the same approval (ran %d times)", library.discarded.Load())
		}
	}
	if n := library.discarded.Load(); n != 0 {
		t.Fatalf("it ran before anyone approved it: %d", n)
	}
	x.send("POST", "/api/apps/library-desk/approve", map[string]any{"session_id": x.sid, "approval_id": pending, "action": "approve"})
	x.idle()
	if n := library.discarded.Load(); n != 1 {
		t.Fatalf("approved, it runs once: %d", n)
	}
}

// Production: asked for something no tool does, an agent searched 16 times in one turn, in other words each time.
func TestToolFocus_SearchesThatLeadNowhereAreStopped(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a daemon")
	}
	library, model := startLibrary(t), startScriptedModel(t)
	manifest := strings.Replace(fmt.Sprintf(libraryApp, model.url, library.url), "budget: 1200", "budget: 1200, max_idle_searches: 2", 1)
	x := startDesk(t, t.TempDir(), model, map[string]string{"app.yaml": manifest})
	search := func(q string) {
		model.play("context_builder__search_tools", map[string]any{"query": q})
	}
	stopped := func() int {
		raw, _ := json.Marshal(model.last(t)["messages"])
		return bytes.Count(raw, []byte("searches_stopped"))
	}

	search("bake a cake")
	search("make a dessert")
	search("prepare something sweet")
	x.turn(map[string]any{"content": "bake a cake"})
	if n := stopped(); n != 1 {
		t.Fatalf("the third search in a row that led to no call is told that no tool does it: %d stopped", n)
	}

	search("bake bread")
	search("lend an item to a member")
	model.play("context_builder__execute_tool", map[string]any{"name": "mcp_library.lend_item", "params": map[string]any{"item": "Dune"}})
	search("renew the loan of an item")
	x.turn(map[string]any{"content": "lend Dune, then renew it"})
	if n := stopped(); n != 1 {
		t.Fatalf("a new turn starts from zero, and running a found tool does too: %d stopped", n)
	}
	if n := library.lent.Load(); n != 1 {
		t.Fatalf("the found tool ran %d times", n)
	}

	search("bake a cake")
	search("make a dessert")
	search("lend_item")
	x.turn(map[string]any{"content": "bake, then lend"})
	if n := stopped(); n != 1 {
		t.Fatalf("a tool searched by its name is always given: %d stopped", n)
	}
}
