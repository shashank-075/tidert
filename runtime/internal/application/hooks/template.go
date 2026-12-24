package hooks

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var templatePattern = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_.\[\]]+)\s*\}\}`)

func renderTemplate(s string, p Payload) string {
	return templatePattern.ReplaceAllStringFunc(s, func(match string) string {
		sub := templatePattern.FindStringSubmatch(match)
		if len(sub) != 2 {
			return ""
		}
		val, ok := resolvePath(sub[1], p)
		if !ok {
			return ""
		}
		return stringify(val)
	})
}

func applyTemplate(v any, p Payload) any {
	switch t := v.(type) {
	case string:
		return renderTemplate(t, p)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			out[k] = applyTemplate(vv, p)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, vv := range t {
			out[i] = applyTemplate(vv, p)
		}
		return out
	}
	return v
}

func resolvePath(path string, p Payload) (any, bool) {
	parts := strings.Split(path, ".")
	if len(parts) == 0 {
		return nil, false
	}
	if parts[0] == "tasks" && len(parts) == 2 {
		switch parts[1] {
		case "summary":
			return p.TasksSummary, true
		case "open":
			return p.OpenTasks, true
		}
		return nil, false
	}
	if parts[0] != "tool" {
		return nil, false
	}
	if len(parts) == 1 {
		return p.ToolName, true
	}
	switch parts[1] {
	case "name":
		return p.ToolName, true
	case "error":
		return p.ToolError, true
	case "result":
		if len(parts) == 2 {
			b, _ := json.Marshal(p.ToolResult)
			return string(b), true
		}
		if v, ok := walk(p.ToolResult, parts[2:]); ok {
			return v, true
		}
		return walk(toolOutput(p.ToolResult), parts[2:])
	case "params":
		if len(parts) == 2 {
			b, _ := json.Marshal(p.ToolArgs)
			return string(b), true
		}
		return walk(p.ToolArgs, parts[2:])
	}
	return nil, false
}

func walk(root any, segments []string) (any, bool) {
	cur := root
	for _, seg := range segments {
		if cur == nil {
			return nil, false
		}
		switch t := cur.(type) {
		case map[string]any:
			next, ok := t[seg]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(t) {
				return nil, false
			}
			cur = t[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

func stringify(v any) string {
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	case int, int32, int64, float32, float64:
		return fmt.Sprintf("%v", t)
	}
	b, err := json.Marshal(v)
	if err == nil {
		return string(b)
	}
	return fmt.Sprintf("%v", v)
}

func toolOutput(result map[string]any) any {
	text, _ := result["text"].(string)
	text = strings.TrimSpace(text)
	if text == "" || (text[0] != '{' && text[0] != '[') {
		return nil
	}
	var out any
	if json.Unmarshal([]byte(text), &out) != nil {
		return nil
	}
	return out
}
