package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type fakeNotifier struct{}

func (fakeNotifier) FileChanged(string, string, ...string) {}

type fakeReloader struct{}

func (fakeReloader) ReloadOwned(context.Context, string, string) error { return nil }

func TestContextHelpers(t *testing.T) {
	base := context.Background()

	if _, ok := IdentityFromContext(base); ok {
		t.Fatal("expected no Identity in empty context")
	}
	wantID := Identity{
		AppID: "app-1", SessionID: "sess-1", UserID: "user-1",
		AgentID: "agent-1", ModuleID: "mod-1", ToolName: "run", Attempt: 2,
	}
	ctx := WithIdentity(base, wantID)
	gotID, ok := IdentityFromContext(ctx)
	if !ok || gotID != wantID {
		t.Fatalf("IdentityFromContext = (%+v, %v), want (%+v, true)", gotID, ok, wantID)
	}

	if IsBackground(base) {
		t.Fatal("IsBackground(base) = true, want false")
	}
	if !IsBackground(WithBackground(base)) {
		t.Fatal("IsBackground(WithBackground) = false, want true")
	}

	// Nil guards keep context clean.
	if LiveSinkFromContext(WithLiveSink(base, nil)) != nil {
		t.Fatal("WithLiveSink(nil) should not attach a writer")
	}
	var buf bytes.Buffer
	if got := LiveSinkFromContext(WithLiveSink(base, &buf)); got != &buf {
		t.Fatal("LiveSinkFromContext did not return attached writer")
	}

	if StdinPipeFromContext(WithStdinPipe(base, nil)) != nil {
		t.Fatal("WithStdinPipe(nil) should not attach a reader")
	}
	r := strings.NewReader("hello")
	if got := StdinPipeFromContext(WithStdinPipe(base, r)); got != r {
		t.Fatal("StdinPipeFromContext did not return attached reader")
	}

	if _, ok := FileChangeNotifierFromContext(WithFileChangeNotifier(base, nil)); ok {
		t.Fatal("WithFileChangeNotifier(nil) should not attach notifier")
	}
	if _, ok := FileChangeNotifierFromContext(WithFileChangeNotifier(base, fakeNotifier{})); !ok {
		t.Fatal("FileChangeNotifierFromContext expected ok=true")
	}

	if _, ok := AppReloaderFromContext(WithAppReloader(base, nil)); ok {
		t.Fatal("WithAppReloader(nil) should not attach reloader")
	}
	if _, ok := AppReloaderFromContext(WithAppReloader(base, fakeReloader{})); !ok {
		t.Fatal("AppReloaderFromContext expected ok=true")
	}

	if _, ok := EventBusFromContext(WithEventBus(base, nil)); ok {
		t.Fatal("WithEventBus(nil) should not attach bus")
	}
	bus := struct{ name string }{name: "bus"}
	gotBus, ok := EventBusFromContext(WithEventBus(base, bus))
	if !ok || gotBus != bus {
		t.Fatalf("EventBusFromContext = (%v, %v), want (%v, true)", gotBus, ok, bus)
	}
}

func TestSpecToJSONSchema(t *testing.T) {
	rawSchema := map[string]any{"type": "string", "format": "uri"}
	spec := Spec{
		Name:        "fetch",
		Description: "Fetch a resource",
		Params: []ParamSpec{
			{
				Name:        "url",
				Type:        "string",
				Description: "Target URL",
				Required:    true,
				Schema:      rawSchema,
			},
			{
				Name:        "method",
				Type:        "string",
				Description: "HTTP method",
				Default:     "GET",
				Enum:        []any{"GET", "POST"},
			},
			{
				Name:        "tags",
				Type:        "array",
				Description: "Labels",
				Items:       &ParamSpec{Type: "string", Description: "Tag value"},
			},
			{
				Name:        "filter",
				Type:        "object",
				Description: "Filter criteria",
				Required:    true,
				Properties: []ParamSpec{
					{Name: "key", Type: "string", Description: "Field", Required: true},
					{Name: "limit", Type: "integer", Description: "Max rows"},
				},
			},
		},
	}

	schema := spec.ToJSONSchema()
	if schema["name"] != "fetch" || schema["description"] != "Fetch a resource" {
		t.Fatalf("unexpected top-level schema: %+v", schema)
	}
	params := schema["parameters"].(map[string]any)
	req := params["required"].([]string)
	if len(req) != 2 || req[0] != "url" || req[1] != "filter" {
		t.Fatalf("required = %v, want [url filter]", req)
	}

	props := params["properties"].(map[string]any)

	// Custom Schema must be cloned so mutating output does not mutate Spec.
	urlProp := props["url"].(map[string]any)
	urlProp["format"] = "mutated"
	if rawSchema["format"] != "uri" {
		t.Fatal("ToJSONSchema did not clone ParamSpec.Schema")
	}

	methodProp := props["method"].(map[string]any)
	if methodProp["default"] != "GET" || len(methodProp["enum"].([]any)) != 2 {
		t.Fatalf("unexpected method prop: %+v", methodProp)
	}

	tagsProp := props["tags"].(map[string]any)
	items := tagsProp["items"].(map[string]any)
	if items["type"] != "string" {
		t.Fatalf("unexpected items schema: %+v", items)
	}

	filterProp := props["filter"].(map[string]any)
	nestedReq := filterProp["required"].([]string)
	if len(nestedReq) != 1 || nestedReq[0] != "key" {
		t.Fatalf("nested required = %v, want [key]", nestedReq)
	}
}

func TestResultJSONOmitsInternalFields(t *testing.T) {
	res := Result{
		Success: true,
		Data:    map[string]any{"count": 3},
		Display: &DisplayHint{Type: "table", Title: "Rows"},
		Diff:    &DiffView{Unified: "--- a\n+++ b"},
		OutputParts: []OutputPart{
			{Kind: OutputImage, Bytes: []byte("secret-bytes"), Mime: "image/png"},
		},
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("json.Marshal(Result) error: %v", err)
	}
	s := string(b)
	if strings.Contains(s, "unified_diff") || strings.Contains(s, "secret-bytes") {
		t.Fatalf("Result JSON leaked internal fields: %s", s)
	}
	if !strings.Contains(s, `"success":true`) || !strings.Contains(s, `"title":"Rows"`) {
		t.Fatalf("Result JSON missing expected fields: %s", s)
	}
}
