package meta_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/context/meta"
	"github.com/tidert/tidert/harness/internal/runtime/context/rerank"
	"github.com/tidert/tidert/harness/internal/runtime/decision"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

func TestCanonicalize(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"filesystem.read", "filesystem.read"},
		{"filesystem__read", "filesystem.read"},
		{"context_builder.search_tools", "context_builder.search_tools"},
		{"context_builder__search_tools", "context_builder.search_tools"},
		{"search_tools", "search_tools"},
		{"a__b__c", "a.b__c"},
		{"", ""},
	} {
		if got := meta.Canonicalize(c.in); got != c.want {
			t.Errorf("Canonicalize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSanitize(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"filesystem.read", "filesystem__read"},
		{"filesystem__read", "filesystem__read"},
		{"bare_name", "bare_name"},
		{"", ""},
	} {
		if got := meta.Sanitize(c.in); got != c.want {
			t.Errorf("Sanitize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRoundTrip_DotUnderscoreDot(t *testing.T) {
	for _, name := range []string{
		"filesystem.read", "shell.bash", "context_builder.search_tools",
	} {
		out := meta.Canonicalize(meta.Sanitize(name))
		if out != name {
			t.Errorf("round-trip lost %q (got %q)", name, out)
		}
	}
}

func TestSplitFQN(t *testing.T) {
	for _, c := range []struct {
		in, mod, act string
	}{
		{"filesystem.read", "filesystem", "read"},
		{"filesystem__read", "filesystem", "read"},
		{"bare", "", "bare"},
		{"", "", ""},
	} {
		m, a := meta.SplitFQN(c.in)
		if m != c.mod || a != c.act {
			t.Errorf("SplitFQN(%q) = (%q, %q), want (%q, %q)",
				c.in, m, a, c.mod, c.act)
		}
	}
}

func TestIsContextBuilderMeta(t *testing.T) {
	wantTrue := []string{
		"context_builder.search_tools",
		"context_builder.get_tool",
		"context_builder.execute_tool",
		"context_builder.list_categories",
		"context_builder.browse_category",
		"context_builder.run_parallel",
		"context_builder.ask_user",
		"context_builder.background_run",
		"context_builder.use_skill",
		"context_builder.call_app",
	}
	wantFalse := []string{
		"filesystem.read",
		"context_builder",
		"",
		"random_tool",
		"context_builder.unknown_primitive",
	}
	for _, n := range wantTrue {
		if !meta.IsContextBuilderMeta(n) {
			t.Errorf("IsContextBuilderMeta(%q) = false, want true", n)
		}
	}
	for _, n := range wantFalse {
		if meta.IsContextBuilderMeta(n) {
			t.Errorf("IsContextBuilderMeta(%q) = true, want false", n)
		}
	}
}

type fakeInner struct {
	mu    sync.Mutex
	count int
	calls []runtime.ToolInvocation
}

func (f *fakeInner) Dispatch(_ context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	f.mu.Lock()
	f.count++
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	return runtime.ToolOutcome{
		Status: "completed",
		Parts: []sessionstore.MessagePart{
			{Type: sessionstore.PartTypeText, Text: "inner ok"},
		},
	}
}

func lookupOf(idx *index.ToolIndex) func(string, string, string) *index.ToolIndex {
	return func(string, string, string) *index.ToolIndex { return idx }
}

func buildTestIndex(t *testing.T) *index.ToolIndex {
	t.Helper()
	universe := []policy.AvailableAction{
		{Module: "filesystem", Action: "read",
			Spec: &tool.Spec{Name: "filesystem.read",
				Description: "Read the contents of a file.",
				RiskLevel:   tool.RiskLow,
				Tags:        []string{"io", "files"},
				Aliases:     []string{"lire"},
				Params: []tool.ParamSpec{
					{Name: "path", Type: "string", Description: "File path", Required: true},
				},
			}},
		{Module: "filesystem", Action: "write",
			Spec: &tool.Spec{Name: "filesystem.write",
				Description: "Write content to a file.",
				RiskLevel:   tool.RiskMedium,
				Tags:        []string{"io", "files"},
			}},
		{Module: "shell", Action: "bash",
			Spec: &tool.Spec{Name: "shell.bash",
				Description: "Execute a Bash command.",
				RiskLevel:   tool.RiskLow,
			}},
	}
	caps := &schema.CapabilitiesConfig{
		DefaultPolicy: schema.CapAuto,
		MaxRiskLevel:  schema.RiskLevel(tool.RiskHigh),
	}
	return index.NewBuilder().Build(true, caps, &schema.Agent{ID: "main"}, universe)
}

func decodeOutcome(t *testing.T, o runtime.ToolOutcome) map[string]any {
	t.Helper()
	if o.Status != "completed" {
		t.Fatalf("status = %q, want completed (err=%q)", o.Status, o.Error)
	}
	if len(o.Parts) == 0 || o.Parts[0].Type != sessionstore.PartTypeText {
		t.Fatalf("no text part in outcome")
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(o.Parts[0].Text), &obj); err != nil {
		t.Fatalf("decode: %v\nraw: %s", err, o.Parts[0].Text)
	}
	return obj
}

func TestSearchTools_BasicHit(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t))}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.search_tools",
		Args: map[string]any{"query": "read file"},
	})
	body := decodeOutcome(t, out)
	hits, _ := body["hits"].([]any)
	if len(hits) == 0 {
		t.Fatal("no hits")
	}
	first := hits[0].(map[string]any)
	if first["name"] != "filesystem.read" {
		t.Errorf("top hit name = %v, want filesystem.read", first["name"])
	}
}

func TestSearchTools_NoQuery_ListsCategories(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t))}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.search_tools",
		Args: map[string]any{},
	})
	if out.Status != "completed" {
		t.Fatalf("no query → list categories : status = %q, want completed", out.Status)
	}
	if len(out.Parts) == 0 || !strings.Contains(out.Parts[0].Text, "categories") {
		t.Errorf("no-query search_tools should return categories, got %+v", out.Parts)
	}
}

func TestSearchTools_Detail_InlinesParams(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t))}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.search_tools",
		Args: map[string]any{"query": "files", "detail": true},
	})
	if out.Status != "completed" {
		t.Fatalf("detail search : status = %q", out.Status)
	}
	txt := out.Parts[0].Text
	if !strings.Contains(txt, "\"params\"") {
		t.Errorf("detail=true must inline params, got %s", txt)
	}
}

func TestSearchTools_CategoryScopedQuery(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t))}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.search_tools",
		Args: map[string]any{"query": "read", "category": "filesystem"},
	})
	if out.Status != "completed" {
		t.Fatalf("scoped search : status = %q", out.Status)
	}
	var got struct {
		Hits []struct {
			Name string `json:"name"`
		} `json:"hits"`
	}
	if err := json.Unmarshal([]byte(out.Parts[0].Text), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, h := range got.Hits {
		if !strings.HasPrefix(h.Name, "filesystem.") {
			t.Errorf("category-scoped search leaked %q (not in filesystem)", h.Name)
		}
	}
}

func TestSearchTools_Category_Browses(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t))}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.search_tools",
		Args: map[string]any{"category": "filesystem"},
	})
	if out.Status != "completed" {
		t.Fatalf("category browse : status = %q, want completed", out.Status)
	}
	if len(out.Parts) == 0 || !strings.Contains(out.Parts[0].Text, "filesystem") {
		t.Errorf("category search_tools should list that domain's tools, got %+v", out.Parts)
	}
}

func TestSearchTools_LimitRespected(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t))}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.search_tools",
		Args: map[string]any{"query": "files", "limit": float64(1)},
	})
	body := decodeOutcome(t, out)
	hits, _ := body["hits"].([]any)
	if len(hits) != 1 {
		t.Errorf("len(hits) = %d, want 1 (limit)", len(hits))
	}
}

func TestGetTool_ReturnsFullSchema(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t))}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.get_tool",
		Args: map[string]any{"name": "filesystem.read"},
	})
	body := decodeOutcome(t, out)
	if body["name"] != "filesystem.read" {
		t.Errorf("name = %v", body["name"])
	}
	params, _ := body["params"].([]any)
	if len(params) != 1 {
		t.Fatalf("params count = %d, want 1", len(params))
	}
	p := params[0].(map[string]any)
	if p["name"] != "path" {
		t.Errorf("param name = %v", p["name"])
	}
	if !p["required"].(bool) {
		t.Errorf("path should be required")
	}
}

func TestGetTool_UnderscoreNameAccepted(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t))}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.get_tool",
		Args: map[string]any{"name": "filesystem__read"},
	})
	body := decodeOutcome(t, out)
	if body["name"] != "filesystem.read" {
		t.Errorf("name = %v (should canonicalize)", body["name"])
	}
}

func TestGetTool_Unknown_Errored(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t))}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.get_tool",
		Args: map[string]any{"name": "nonexistent.tool"},
	})
	if out.Status != "errored" {
		t.Errorf("unknown : status = %q", out.Status)
	}
	if !strings.Contains(out.Error, "not found") {
		t.Errorf("error should mention 'not found' : %q", out.Error)
	}
}

func TestListCategories_ReturnsAllModules(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t))}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.list_categories",
	})
	body := decodeOutcome(t, out)
	cats, _ := body["categories"].([]any)
	if len(cats) != 2 {
		t.Fatalf("len(categories) = %d, want 2 (filesystem + shell)", len(cats))
	}
}

func TestBrowseCategory_FirstPage(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), BrowsePageSize: 10}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.browse_category",
		Args: map[string]any{"category": "filesystem"},
	})
	body := decodeOutcome(t, out)
	tools, _ := body["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("len(tools) = %d, want 2 (read + write)", len(tools))
	}
	if body["total"].(float64) != 2 {
		t.Errorf("total = %v, want 2", body["total"])
	}
}

func TestBrowseCategory_Unknown_Errored(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t))}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.browse_category",
		Args: map[string]any{"category": "unknown"},
	})
	if out.Status != "errored" {
		t.Errorf("unknown category : status = %q", out.Status)
	}
}

func TestBrowseCategory_Pagination(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), BrowsePageSize: 1}
	out1 := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.browse_category",
		Args: map[string]any{"category": "filesystem", "page": float64(1)},
	})
	body1 := decodeOutcome(t, out1)
	tools1, _ := body1["tools"].([]any)
	if len(tools1) != 1 {
		t.Fatalf("page 1 : len = %d, want 1", len(tools1))
	}
	out2 := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.browse_category",
		Args: map[string]any{"category": "filesystem", "page": float64(2)},
	})
	body2 := decodeOutcome(t, out2)
	tools2, _ := body2["tools"].([]any)
	if len(tools2) != 1 {
		t.Fatalf("page 2 : len = %d, want 1", len(tools2))
	}
	if tools1[0].(map[string]any)["name"] == tools2[0].(map[string]any)["name"] {
		t.Error("page 1 and page 2 returned the same tool")
	}
	out3 := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.browse_category",
		Args: map[string]any{"category": "filesystem", "page": float64(3)},
	})
	body3 := decodeOutcome(t, out3)
	tools3, _ := body3["tools"].([]any)
	if len(tools3) != 0 {
		t.Errorf("page 3 : len = %d, want 0 (past end)", len(tools3))
	}
}

func TestExecuteTool_DispatchesViaInner(t *testing.T) {
	inner := &fakeInner{}
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), Inner: inner}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.execute_tool",
		Args: map[string]any{
			"name":   "filesystem.read",
			"params": map[string]any{"path": "/etc/hosts"},
		},
	})
	if out.Status != "completed" {
		t.Fatalf("status = %q, err=%q", out.Status, out.Error)
	}
	if inner.count != 1 {
		t.Fatalf("inner.count = %d, want 1", inner.count)
	}
	if inner.calls[0].Name != "filesystem.read" {
		t.Errorf("inner saw name = %q, want filesystem.read", inner.calls[0].Name)
	}
	if inner.calls[0].Args["path"] != "/etc/hosts" {
		t.Errorf("path lost : %v", inner.calls[0].Args)
	}
}

func TestExecuteTool_MissingName_Errored(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t))}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.execute_tool",
		Args: map[string]any{"params": map[string]any{}},
	})
	if out.Status != "errored" {
		t.Errorf("missing name : status = %q", out.Status)
	}
}

// A model that has nothing to call called execute_tool("noop") to finish, 24 times in one morning; the policy gates
// refused it for having no spec ("cannot assess risk_level"), which told the model nothing.
func TestExecuteTool_AnUnknownToolIsNamedWithTheClosestOnes(t *testing.T) {
	inner := &fakeInner{}
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), Inner: inner}
	for _, name := range []string{"noop", "filesystem.reed"} {
		out := d.Dispatch(context.Background(), runtime.ToolInvocation{
			Name: "context_builder.execute_tool",
			Args: map[string]any{"name": name, "params": map[string]any{}},
		})
		if out.Status != "errored" || !strings.Contains(out.Error, "there is no tool named") || !strings.Contains(out.Error, "No tool is needed to finish") {
			t.Fatalf("%s: %q %q", name, out.Status, out.Error)
		}
	}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.execute_tool",
		Args: map[string]any{"name": "filesystem.reed", "params": map[string]any{}},
	})
	if !strings.Contains(out.Error, "Closest tools: filesystem.read") {
		t.Errorf("the closest tool must be named: %q", out.Error)
	}
	if inner.count != 0 {
		t.Errorf("an unknown tool must never reach the inner dispatcher: %d calls", inner.count)
	}
}

func TestExecuteTool_FlattenedArgs(t *testing.T) {
	inner := &fakeInner{}
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), Inner: inner}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.execute_tool",
		Args: map[string]any{
			"name": "filesystem.read",
			"path": "/etc/hosts",
		},
	})
	if out.Status != "completed" {
		t.Fatalf("status = %q, err=%q", out.Status, out.Error)
	}
	if inner.count != 1 || inner.calls[0].Args["path"] != "/etc/hosts" {
		t.Errorf("flat args lost : %+v", inner.calls[0].Args)
	}
	if _, ok := inner.calls[0].Args["name"]; ok {
		t.Errorf("meta `name` key leaked into inner args")
	}
}

func TestExecuteTool_ArgumentsAlias(t *testing.T) {
	inner := &fakeInner{}
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), Inner: inner}
	d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.execute_tool",
		Args: map[string]any{
			"name":      "filesystem.read",
			"arguments": map[string]any{"path": "/x"},
		},
	})
	if inner.count != 1 || inner.calls[0].Args["path"] != "/x" {
		t.Errorf("arguments-alias lost : %+v", inner.calls)
	}
}

func TestExecuteTool_ParamsTakesPrecedence(t *testing.T) {
	inner := &fakeInner{}
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), Inner: inner}
	d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.execute_tool",
		Args: map[string]any{
			"name":   "filesystem.read",
			"params": map[string]any{"path": "/canonical"},
			"path":   "/flat",
		},
	})
	if inner.calls[0].Args["path"] != "/canonical" {
		t.Errorf("params precedence broken : got %v", inner.calls[0].Args["path"])
	}
}

func TestExecuteTool_ParamsStringParses(t *testing.T) {
	inner := &fakeInner{}
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), Inner: inner}
	d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.execute_tool",
		Args: map[string]any{
			"name":   "filesystem.read",
			"params": `{"path":"/from/string"}`,
		},
	})
	if len(inner.calls) != 1 || inner.calls[0].Args["path"] != "/from/string" {
		t.Fatalf("string params not decoded : calls=%d args=%v", len(inner.calls), inner.calls)
	}
}

func TestExecuteTool_ParamsStringWithRawNewlineRepaired(t *testing.T) {
	inner := &fakeInner{}
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), Inner: inner}
	raw := "{\"path\":\"a.txt\",\"content\":\"line one\nline two\"}"
	d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.execute_tool",
		Args: map[string]any{
			"name":   "filesystem.write",
			"params": raw,
		},
	})
	if len(inner.calls) != 1 {
		t.Fatalf("raw-newline params not repaired : calls=%d", len(inner.calls))
	}
	if got := inner.calls[0].Args["content"]; got != "line one\nline two" {
		t.Fatalf("content mismatch after repair : got %q", got)
	}
}

func TestExecuteTool_ParamsStringWithExtraClosingBracesRepaired(t *testing.T) {
	inner := &fakeInner{}
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), Inner: inner}
	raw := `{"path":"a.txt","content":{"steps":{"a":{"kind":"info"}}}}}}` + "\n"
	d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.execute_tool",
		Args: map[string]any{
			"name":   "filesystem.write",
			"params": raw,
		},
	})
	if len(inner.calls) != 1 {
		t.Fatalf("params with extra closing braces not repaired : calls=%d", len(inner.calls))
	}
	if got := inner.calls[0].Args["path"]; got != "a.txt" {
		t.Fatalf("path mismatch after repair : got %v", got)
	}
}

func TestExecuteTool_ParamsStringWithTrailingContentStillErrors(t *testing.T) {
	inner := &fakeInner{}
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), Inner: inner}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.execute_tool",
		Args: map[string]any{
			"name":   "filesystem.write",
			"params": `{"path":"a.txt"} {"path":"b.txt"}`,
		},
	})
	if len(inner.calls) != 0 || out.Status != "errored" {
		t.Fatalf("a second value after the params must not be dropped silently : calls=%v status=%q", inner.calls, out.Status)
	}
}

func TestExecuteTool_MalformedParamsErrorsNotEmpty(t *testing.T) {
	inner := &fakeInner{}
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), Inner: inner}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.execute_tool",
		Args: map[string]any{
			"name":   "filesystem.write",
			"params": `{"path":"a.txt","content":"x": 1}`,
		},
	})
	if len(inner.calls) != 0 {
		t.Fatalf("malformed params reached the target tool : %v", inner.calls)
	}
	if out.Status != "errored" || !strings.Contains(out.Error, "not valid JSON") {
		t.Fatalf("want honest parse error, got status=%q err=%q", out.Status, out.Error)
	}
}

func TestExecuteTool_BareNameReachesInner(t *testing.T) {
	inner := &fakeInner{}
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), Inner: inner}
	for _, name := range []string{"read", "filesystem.read"} {
		inner.calls = nil
		d.Dispatch(context.Background(), runtime.ToolInvocation{
			Name: "context_builder.execute_tool",
			Args: map[string]any{"name": name, "params": map[string]any{"path": "/x"}},
		})
		if len(inner.calls) != 1 || inner.calls[0].Name != "filesystem.read" {
			t.Fatalf("execute_tool(name=%q) → inner %v, want filesystem.read", name, inner.calls)
		}
	}
}

func TestResolveToolName_BareResolves(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t))}
	cases := map[string]string{
		"read":            "filesystem.read",
		"write":           "filesystem.write",
		"bash":            "shell.bash",
		"filesystem.read": "filesystem.read",
		"nonexistent":     "nonexistent",
	}
	for in, want := range cases {
		if got := d.ResolveToolName("app", "main", "", in); got != want {
			t.Errorf("ResolveToolName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAutoRoute_DotForm_GoesToInner(t *testing.T) {
	inner := &fakeInner{}
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), Inner: inner}
	d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "filesystem.read",
		Args: map[string]any{"path": "/x"},
	})
	if inner.count != 1 {
		t.Fatalf("inner not called : count=%d", inner.count)
	}
	if inner.calls[0].Name != "filesystem.read" {
		t.Errorf("inner saw %q, want filesystem.read", inner.calls[0].Name)
	}
}

func TestAutoRoute_UnderscoreForm_Canonicalized(t *testing.T) {
	inner := &fakeInner{}
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t)), Inner: inner}
	d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "filesystem__read",
		Args: map[string]any{"path": "/x"},
	})
	if inner.count != 1 {
		t.Fatal("inner not called")
	}
	if inner.calls[0].Name != "filesystem.read" {
		t.Errorf("inner saw %q, want filesystem.read (canonicalized)",
			inner.calls[0].Name)
	}
}

func TestNoInner_ReturnsClearError(t *testing.T) {
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(buildTestIndex(t))}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "filesystem.read",
		Args: map[string]any{"path": "/x"},
	})
	if out.Status != "errored" {
		t.Fatalf("nil Inner : status = %q, want errored", out.Status)
	}
	if !strings.Contains(out.Error, "not wired") {
		t.Errorf("error should say 'not wired' : %q", out.Error)
	}
}

// A focused search shows the best tools with their parameters and the next ones by name, all granted to the agent,
// none twice, and tells the agent how to conclude that no tool does the job.
func TestSearchTools_Focused_ListsTheNextClosestTools(t *testing.T) {
	universe := make([]policy.AvailableAction, 0, 20)
	for i := 0; i < 20; i++ {
		name := fmt.Sprintf("invoice_step_%02d", i)
		universe = append(universe, policy.AvailableAction{Module: "billing", Action: name, Spec: &tool.Spec{
			Name: "billing." + name, Description: fmt.Sprintf("Invoice step %d. More detail here.", i), RiskLevel: tool.RiskLow,
		}})
	}
	caps := &schema.CapabilitiesConfig{DefaultPolicy: schema.CapAuto, MaxRiskLevel: schema.RiskLevel(tool.RiskHigh)}
	idx := index.NewBuilder().Build(true, caps, &schema.Agent{ID: "main"}, universe)
	idx.Focused = true
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(idx)}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.search_tools", Args: map[string]any{"query": "invoice step", "limit": 4},
	})
	var res struct {
		Hits []struct{ Name string }        `json:"hits"`
		Also []struct{ Name, About string } `json:"also"`
		Note string                         `json:"note"`
	}
	if len(out.Parts) == 0 {
		t.Fatal("empty outcome")
	}
	if err := json.Unmarshal([]byte(out.Parts[0].Text), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 4 || len(res.Also) != meta.AlsoConsider {
		t.Fatalf("hits %d, also %d; want 4 and %d", len(res.Hits), len(res.Also), meta.AlsoConsider)
	}
	seen := map[string]bool{}
	for _, h := range res.Hits {
		seen[h.Name] = true
	}
	for _, a := range res.Also {
		if seen[a.Name] {
			t.Errorf("%s is both a hit and in also", a.Name)
		}
		if strings.Contains(a.About, "More detail") {
			t.Errorf("also gives one sentence, got %q", a.About)
		}
	}
	if !strings.Contains(res.Note, "no tool does it") {
		t.Errorf("the note must say how to conclude that no tool does the job: %q", res.Note)
	}
}

// The outcome of a search says, for the trace only, how it was ranked and what the decision model did.
func TestSearchTools_RecordsHowTheSearchWasRanked(t *testing.T) {
	idx := buildTestIndex(t)
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(idx)}
	out := d.Dispatch(context.Background(), runtime.ToolInvocation{
		Name: "context_builder.search_tools", Args: map[string]any{"query": "read file"},
	})
	if out.Metadata["search_ranking"] != "keyword" {
		t.Fatalf("metadata = %v, want search_ranking keyword", out.Metadata)
	}
	if _, ok := out.Metadata["search_decision"]; ok {
		t.Fatal("no decision model is configured: no decision entry")
	}
	if strings.Contains(out.Parts[0].Text, "search_ranking") {
		t.Fatal("the ranking is for the trace, not for the agent")
	}
}

// A tool the agent already has in its list leaves its place to another result, and is named so the agent calls it.
func TestSearchTools_Focused_DoesNotSpendAPlaceOnAToolAlreadyInTheList(t *testing.T) {
	idx := buildTestIndex(t)
	idx.Focused = true
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(idx)}
	search := func(ctx context.Context) (hits []string, loaded []string) {
		out := d.Dispatch(ctx, runtime.ToolInvocation{Name: "context_builder.search_tools", Args: map[string]any{"query": "file", "limit": 1}})
		var res struct {
			Hits   []struct{ Name string } `json:"hits"`
			Loaded []string                `json:"already_in_your_list"`
		}
		if err := json.Unmarshal([]byte(out.Parts[0].Text), &res); err != nil {
			t.Fatal(err)
		}
		for _, h := range res.Hits {
			hits = append(hits, h.Name)
		}
		return hits, res.Loaded
	}
	before, loaded := search(context.Background())
	if len(before) != 1 || len(loaded) != 0 {
		t.Fatalf("hits %v loaded %v", before, loaded)
	}
	ctx := runtime.WithOfferedTools(context.Background(), []llm.ToolSpec{{Name: strings.ReplaceAll(before[0], ".", "__")}})
	after, loaded := search(ctx)
	if len(after) != 1 || after[0] == before[0] {
		t.Fatalf("hits %v: the place must go to a tool the agent does not have", after)
	}
	if len(loaded) != 1 || loaded[0] != before[0] {
		t.Fatalf("loaded %v, want %v named as already in the list", loaded, before)
	}
}

// A gateway refuses a decision that comes without the user's token. The search once dropped the turn's context, so the
// token never left the runtime.
func TestSearchTools_AsksTheDecisionModelWithTheUsersToken(t *testing.T) {
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Header.Get("authorization"))
		_, _ = w.Write([]byte(`{"answers":{"tool":{"probabilities":{"read":0.9}}}}`))
	}))
	defer srv.Close()
	idx := buildTestIndex(t)
	idx.Reranker = &rerank.SystemOne{Model: &decision.SystemOne{URL: srv.URL, UserToken: true}}
	d := &meta.MetaDispatcher{IndexLookup: lookupOf(idx)}
	ctx := llm.WithUserJWT(context.Background(), "token-of-ada")

	out := d.Dispatch(ctx, runtime.ToolInvocation{Name: "context_builder.search_tools", Args: map[string]any{"query": "file"}})
	if out.Metadata["search_ranking"] != "decision" {
		t.Fatalf("metadata = %v, want the decision model's ranking", out.Metadata)
	}
	d.Dispatch(ctx, runtime.ToolInvocation{Name: "context_builder.execute_tool", Args: map[string]any{"name": "file_reader"}})
	if len(sent) != 2 {
		t.Fatalf("%d requests, want one for the search and one for the closest tools of an unknown name", len(sent))
	}
	for _, token := range sent {
		if token != "Bearer token-of-ada" {
			t.Errorf("sent %q", token)
		}
	}
}
