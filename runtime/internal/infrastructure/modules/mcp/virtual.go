package mcp

import (
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

var (
	highRiskRe = regexp.MustCompile(`(?:^|_)(?:delete|drop|destroy|remove|kill|purge|truncate|wipe)(?:_|$)`)
	lowRiskRe  = regexp.MustCompile(`(?:^|_)(?:get|list|search|read|describe|count|fetch|check|browse|view|show|info|status|ping|health)(?:_|$)`)
)

var pathParamNames = map[string]bool{
	"path": true, "file_path": true, "filepath": true, "filename": true,
	"dir": true, "directory": true, "folder": true, "cwd": true, "workdir": true,
	"workspace": true, "source": true, "src": true, "target": true, "dst": true,
	"destination": true, "output": true, "input_path": true, "output_path": true,
}

func (m *Module) LiveTools(ctx context.Context) []tool.Spec {
	keys := m.ensureConnected(ctx, "")
	var out []tool.Spec
	for _, id := range slices.Sorted(maps.Keys(keys)) {
		srv, up := m.pool.liveOf(keys[id])
		if !up {
			continue
		}
		// The model APIs refuse a whole request in which two tools have one name.
		named := map[string]bool{}
		add := func(specs ...tool.Spec) {
			for _, s := range specs {
				if !named[s.Name] {
					named[s.Name] = true
					out = append(out, s)
				}
			}
		}
		for _, t := range srv.tools {
			if t != nil {
				add(virtualToolSpec(id, t))
			}
		}
		if srv.hasPrompts {
			add(promptTools(id)...)
		}
		if srv.hasResources {
			add(resourceTools(id)...)
		}
	}
	return out
}

func virtualToolSpec(server string, t *mcpsdk.Tool) tool.Spec {
	risk, irreversible := toolRisk(t)
	desc := strings.TrimSpace(t.Description)
	if desc == "" {
		desc = "Tool " + t.Name + " on MCP server " + server + "."
	}
	return tool.Spec{
		Name:         "mcp_" + server + "__" + t.Name,
		Description:  desc,
		Params:       schemaToParams(t.InputSchema),
		RiskLevel:    risk,
		Irreversible: irreversible,
		Internal:     !callableBy(t, forModel),
		Tags:         append([]string{"mcp", server}, groupsOf(t)...),
	}
}

const GroupsKey = "runtime/groups"

func groupsOf(t *mcpsdk.Tool) []string {
	var groups []string
	for _, g := range list(t.Meta[GroupsKey]) {
		if s := strings.TrimSpace(text(g)); s != "" && len(groups) < 16 {
			groups = append(groups, s)
		}
	}
	return groups
}

func promptTools(server string) []tool.Spec {
	pre := "mcp_" + server + "__"
	tags := []string{"mcp", server, "prompt"}
	return []tool.Spec{
		{Name: pre + "list_prompts", Description: "List the prompt templates offered by MCP server " + server + ".", RiskLevel: tool.RiskLow, Tags: tags},
		{Name: pre + "get_prompt", Description: "Fetch a prompt template from MCP server " + server + ".",
			Params: []tool.ParamSpec{
				{Name: "prompt_name", Type: "string", Description: "Name of the prompt.", Required: true},
				{Name: "arguments", Type: "object", Description: "Template arguments."},
			},
			RiskLevel: tool.RiskLow, Tags: tags},
	}
}

func resourceTools(server string) []tool.Spec {
	pre := "mcp_" + server + "__"
	tags := []string{"mcp", server, "resource"}
	return []tool.Spec{
		{Name: pre + "list_resources", Description: "List the resources offered by MCP server " + server + ".", RiskLevel: tool.RiskLow, Tags: tags},
		{Name: pre + "read_resource", Description: "Read a resource from MCP server " + server + ".",
			Params: []tool.ParamSpec{
				{Name: "uri", Type: "string", Description: "Resource URI (server-namespaced, not a workspace path).", Required: true, Path: false},
			},
			RiskLevel: tool.RiskLow, Tags: tags},
	}
}

// toolRisk reads the risk of a server's tool from its annotations, then from
// its name. An explicit destructive hint makes it high and irreversible; a
// read-only hint makes it low. A tool whose name destroys (delete_, drop_…)
// stays high whatever its hints say. Without hints, the name decides.
func toolRisk(t *mcpsdk.Tool) (tool.RiskLevel, bool) {
	risk, irreversible := inferRisk(t.Name)
	ann := t.Annotations
	switch {
	case ann == nil || risk == tool.RiskHigh:
		return risk, irreversible
	case ann.DestructiveHint != nil && *ann.DestructiveHint:
		return tool.RiskHigh, true
	case ann.ReadOnlyHint:
		return tool.RiskLow, false
	}
	return risk, irreversible
}

func inferRisk(name string) (tool.RiskLevel, bool) {
	n := strings.ToLower(name)
	if highRiskRe.MatchString(n) {
		return tool.RiskHigh, true
	}
	if lowRiskRe.MatchString(n) {
		return tool.RiskLow, false
	}
	return tool.RiskMedium, false
}

func schemaToParams(input any) []tool.ParamSpec {
	if input == nil {
		return nil
	}
	b, err := json.Marshal(input)
	if err != nil {
		return nil
	}
	var s inputSchema
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	if s.composed() {
		s.flatten(document(b))
	}
	if len(s.Properties) == 0 {
		return nil
	}
	required := make(map[string]bool, len(s.Required))
	for _, r := range s.Required {
		required[r] = true
	}
	var root map[string]any
	out := make([]tool.ParamSpec, 0, len(s.Properties))
	for _, name := range slices.Sorted(maps.Keys(s.Properties)) {
		p := s.Properties[name]
		schema := p
		if hasReference(p) {
			if root == nil {
				root = document(b)
			}
			p, schema = withoutReferences(root, p)
		}
		out = append(out, tool.ParamSpec{
			Name:        name,
			Type:        schemaType(p["type"]),
			Description: text(p["description"]),
			Required:    required[name],
			Enum:        list(p["enum"]),
			Schema:      schema,
			Path:        pathParamNames[strings.ToLower(name)],
		})
	}
	return out
}

func text(v any) string {
	s, _ := v.(string)
	return s
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

func document(raw []byte) map[string]any {
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	return doc
}

// withoutReferences returns the description of a parameter that points to shared definitions, and its schema with those
// definitions written in place. The schema is nil when it cannot stand alone: the parameter then keeps its simple form,
// with the type of the definition it points to.
func withoutReferences(root, p map[string]any) (map[string]any, map[string]any) {
	in := &inliner{root: root, left: maxInlinedNodes}
	if whole, ok := in.inline(p, nil); ok {
		return whole, whole
	}
	simple := maps.Clone(p)
	if ref, points := p["$ref"].(string); points && simple["type"] == nil {
		if target, found := in.target(ref); found {
			simple["type"] = target["type"]
		}
	}
	return simple, nil
}

func hasReference(v any) bool {
	switch val := v.(type) {
	case map[string]any:
		for k, item := range val {
			if _, named := item.(string); named && (k == "$ref" || k == "$dynamicRef") {
				return true
			}
			if hasReference(item) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(val, hasReference)
	}
	return false
}

func schemaType(t any) string {
	switch v := t.(type) {
	case string:
		return v
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok && s != "null" {
				return s
			}
		}
	}
	return "string"
}
