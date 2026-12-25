package server

import (
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

const v1SurfaceFile = "testdata/v1_surface.txt"

func v1CurrentSurface() []string {
	var out []string
	for path, ops := range v1OpenAPIPaths() {
		for method := range ops {
			out = append(out, "route "+strings.ToUpper(method)+" "+path)
		}
	}
	var walk func(prefix string, schema map[string]any)
	walk = func(prefix string, schema map[string]any) {
		props, _ := schema["properties"].(map[string]any)
		for name, sub := range props {
			out = append(out, "field "+prefix+"."+name)
			if m, ok := sub.(map[string]any); ok {
				walk(prefix+"."+name, m)
			}
		}
	}
	for name, schema := range v1OpenAPISchemas() {
		out = append(out, "object "+name)
		if m, ok := schema.(map[string]any); ok {
			walk(name, m)
		}
	}
	sort.Strings(out)
	return out
}

func TestV1SurfaceContract_NothingPublishedIsRemovedOrRenamed(t *testing.T) {
	raw, err := os.ReadFile(v1SurfaceFile)
	if err != nil {
		t.Fatalf("%s lists the published /v1 surface: %v", v1SurfaceFile, err)
	}
	published := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		published[line] = true
	}
	current := map[string]bool{}
	var added []string
	for _, line := range v1CurrentSurface() {
		current[line] = true
		if !published[line] {
			added = append(added, line)
		}
	}
	var removed []string
	for line := range published {
		if !current[line] {
			removed = append(removed, line)
		}
	}
	sort.Strings(removed)
	if len(removed) > 0 {
		t.Errorf("/v1 promises applications that nothing is removed or renamed (docs-site/docs/versioning.md#the-v1-api), and these are gone:\n  %s\nPut them back: applications in production use them. A breaking change goes to /v2 (CONTRIBUTING.md#never-break-v1).", strings.Join(removed, "\n  "))
	}
	if len(added) > 0 {
		t.Errorf("new /v1 surface, which stays for the life of /v1 once released:\n  %s\nDocument it, then add these lines to %s.", strings.Join(added, "\n  "), v1SurfaceFile)
	}
}

func TestV1SurfaceContract_EveryFieldOfAPartIsInTheSpec(t *testing.T) {
	schema, _ := v1OpenAPISchemas()["MessagePart"].(map[string]any)
	props, _ := schema["properties"].(map[string]any)
	kinds := map[string]bool{}
	if typ, ok := props["type"].(map[string]any); ok {
		for _, k := range typ["enum"].([]string) {
			kinds[k] = true
		}
	}
	question := map[string]any{"response_type": "answer", "content": "c", "steps": []any{"s"}, "approve_label": "ok", "deny_label": "no", "choices": []any{"a"},
		"recommended": "a", "allow_multiple": true, "allow_custom": true, "form": map[string]any{}, "card": "Refund?", "guard": map[string]any{"rule": "r"},
		"min_select": 1.0, "max_select": 2.0, "default": "a", "placeholder": "p", "multiline": true, "accept_files": true}
	parts := []map[string]any{
		{"type": "text", "text": "t"},
		{"type": "thinking", "text": "t"},
		{"type": "attachment", "hash": "h", "name": "n", "mime": "m", "size": 1},
		v1ToolPartOf(&sessionstore.ToolCallState{CallID: "c1", Name: "mcp_shop.refund", Arguments: map[string]any{"intent": "i"}, Status: "completed", Output: `{"ok":true}`,
			Error: "e", StartedAt: 1, CompletedAt: 2, DurationMs: 1, UnifiedDiff: "d", Files: []sessionstore.BlobRef{{Hash: "h"}}}, "", true),
		v1ApprovalPartOf(&sessionstore.ApprovalState{ID: "a1", Kind: "question", Payload: question, Status: "answered", Reason: "r", RequestReason: "q", CreatedAt: 1, ResolvedAt: 2,
			ToolName: "mcp_shop.refund", ToolParams: map[string]any{"o": 1}}, ""),
		v1SubagentPartOf(sessionstore.ChildAgent{RunID: "r1", ParentRunID: "r0", Kind: "k", ChildSessionID: "c", Status: "completed", ResultSummary: "s", Task: "t", Error: "e",
			SpawnedAt: 1, CompletedAt: 2, ToolCalls: 1, TokensIn: 1, TokensOut: 1, DurationMs: 1, CurrentTool: "x"}),
	}
	for _, part := range parts {
		if !kinds[part["type"].(string)] {
			t.Errorf("part type %v is not in the spec's enum", part["type"])
		}
		for k := range part {
			if _, ok := props[k]; !ok {
				t.Errorf("a %v part carries %q, which /v1/openapi.json's MessagePart does not declare", part["type"], k)
			}
		}
	}
}

func TestV1SurfaceContract_EveryApprovalFieldIsInTheSpec(t *testing.T) {
	schema, _ := v1OpenAPISchemas()["Approval"].(map[string]any)
	props, _ := schema["properties"].(map[string]any)
	typ := reflect.TypeOf(v1Approval{})
	for i := range typ.NumField() {
		tag := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
		if tag == "" || tag == "-" {
			continue
		}
		if _, ok := props[tag]; !ok {
			t.Errorf("an approval carries %q, which /v1/openapi.json's Approval does not declare", tag)
		}
	}
}

func TestV1_AReloadedQuestionKeepsItsWholeForm(t *testing.T) {
	ap := &sessionstore.ApprovalState{ID: "a1", Kind: "question", Status: "pending", Reason: "Pick two", Payload: map[string]any{
		"choices": []any{"a", "b", "c"}, "allow_multiple": true, "min_select": 2.0, "max_select": 3.0,
		"default": "a", "placeholder": "Type here", "multiline": true, "accept_files": true,
	}}
	view := v1BuildApprovalView(ap, "")
	if view.MinSelect != 2 || view.MaxSelect != 3 || view.Default != "a" || view.Placeholder != "Type here" || !view.Multiline || !view.AcceptFiles {
		t.Fatalf("GET /approvals loses what approval.requested said: %+v", view)
	}
	part := v1ApprovalPartOf(ap, "")
	for _, k := range []string{"min_select", "max_select", "default", "placeholder", "multiline", "accept_files"} {
		if _, ok := part[k]; !ok {
			t.Errorf("a reloaded question part loses %q", k)
		}
	}
}
