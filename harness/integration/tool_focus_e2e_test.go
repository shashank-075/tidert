package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tidert/tidert/harness/hostwire"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/config"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/server"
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
	home := t.TempDir()
	t.Setenv("TIDE_EGRESS_GUARD", "0")
	t.Setenv("TIDE_DATA_DIR", home)
	source := filepath.Join(home, "src", "library-desk")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "app.yaml"), []byte(fmt.Sprintf(libraryApp, model.url, library.url)), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	cfg := config.Defaults()
	cfg.Server.Host, cfg.Server.Port = "127.0.0.1", port
	cfg.Database.DSN = filepath.Join(home, "d.db")
	cfg.Sessions.Root = filepath.Join(home, "sessions")
	cfg.Apps.Root, cfg.Apps.Install = filepath.Join(home, "apps"), []string{source}
	cfg.Background.Manage = false
	cfg.Logging.Level = "error"
	cfg.Workers.Embeddings.Count, cfg.Workers.Tokenizer.Count = 0, 0
	d, err := server.Build(&cfg, hostwire.Build)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- d.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(20 * time.Second):
		}
	})
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	send := func(method, path string, body any) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, base+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-User-ID", "ada")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out := map[string]any{}
		b, _ := io.ReadAll(res.Body)
		_ = json.Unmarshal(b, &out)
		if res.StatusCode >= 300 {
			t.Fatalf("%s: %d %s", path, res.StatusCode, b)
		}
		return out
	}
	for until := time.Now().Add(60 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if res, err := http.Get(base + "/health"); err == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK && d.LLM() != nil {
				break
			}
		}
		if time.Now().After(until) {
			t.Fatal("daemon not ready")
		}
	}
	send("PUT", "/api/apps/library-desk/byok", map[string]any{"enabled": true})
	sid, _ := send("POST", "/api/apps/library-desk/sessions", map[string]any{})["session_id"].(string)
	say := func(body map[string]any) {
		t.Helper()
		send("POST", "/api/apps/library-desk/sessions/"+sid+"/messages", body)
	}
	idle := func() {
		t.Helper()
		for until := time.Now().Add(30 * time.Second); d.IsSessionRunning(sid); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(until) {
				model.mu.Lock()
				n := len(model.asked)
				model.mu.Unlock()
				st, _ := d.SessionStore().State(sid)
				var tail []string
				for _, m := range st.Snapshot().Messages {
					tail = append(tail, m.Role+":"+m.Content)
				}
				var evs []string
				for _, a := range st.Snapshot().Approvals {
					evs = append(evs, a.Kind+"/"+a.Status+"/"+a.ToolName+"/"+a.Reason)
				}
				t.Fatalf("the turn did not end; model asked %d times; approvals %q; last %q", n, evs, tail[len(tail)-1][:min(300, len(tail[len(tail)-1]))])
			}
		}
	}
	asked := func() int {
		model.mu.Lock()
		defer model.mu.Unlock()
		return len(model.asked)
	}
	turn := func(body map[string]any) []string {
		t.Helper()
		before := asked()
		say(body)
		for until := time.Now().Add(30 * time.Second); asked() == before; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(until) {
				t.Fatal("the model was not asked")
			}
		}
		idle()
		return toolNames(model.last(t))
	}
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
	say(map[string]any{"content": "throw it away"})
	pending := ""
	for until := time.Now().Add(20 * time.Second); pending == ""; time.Sleep(20 * time.Millisecond) {
		st, err := d.SessionStore().State(sid)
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
	send("POST", "/api/apps/library-desk/approve", map[string]any{"session_id": sid, "approval_id": pending, "action": "approve"})
	idle()
	if n := library.discarded.Load(); n != 1 {
		t.Fatalf("approved, it runs once: %d", n)
	}
}
