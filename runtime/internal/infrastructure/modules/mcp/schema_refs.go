package mcp

import (
	"maps"
	"net/url"
	"strconv"
	"strings"
)

// maxInlinedNodes bounds what one parameter's schema may become once its references are written in place. A few
// definitions that each point twice at the next one double at every step: a small schema could otherwise fill the memory.
const maxInlinedNodes = 20_000

// inliner writes the definitions a schema points to in place of its references, so that each parameter can be sent to
// the model on its own.
type inliner struct {
	root map[string]any
	left int
}

// inline returns the schema without references. It reports false when a reference leads nowhere in the document, or
// when the result would be too large.
func (in *inliner) inline(schema map[string]any, open []string) (map[string]any, bool) {
	if in.left--; in.left < 0 {
		return nil, false
	}
	if _, dynamic := schema["$dynamicRef"].(string); dynamic {
		return nil, false
	}
	ref, points := schema["$ref"].(string)
	if !points {
		return in.children(schema, open)
	}
	target, found := in.target(ref)
	if !found {
		return nil, false
	}
	beside := maps.Clone(schema)
	delete(beside, "$ref")
	for _, seen := range open {
		if seen == ref {
			if target["type"] != nil {
				beside["type"] = target["type"]
			}
			return in.children(beside, open)
		}
	}
	out, ok := in.inline(target, append(open[:len(open):len(open)], ref))
	if !ok {
		return nil, false
	}
	beside, ok = in.children(beside, open)
	if !ok {
		return nil, false
	}
	maps.Copy(out, beside)
	return out, true
}

func (in *inliner) children(schema map[string]any, open []string) (map[string]any, bool) {
	out := make(map[string]any, len(schema))
	for key, v := range schema {
		switch key {
		case "const", "default", "enum", "examples":
			out[key] = v
			continue
		case "properties", "patternProperties", "$defs", "definitions", "dependentSchemas":
			if named, ok := v.(map[string]any); ok {
				kept, ok := in.named(named, open)
				if !ok {
					return nil, false
				}
				out[key] = kept
				continue
			}
		}
		item, ok := in.value(v, open)
		if !ok {
			return nil, false
		}
		out[key] = item
	}
	return out, true
}

// named handles a map whose keys are names chosen by the server, not words of JSON Schema.
func (in *inliner) named(schemas map[string]any, open []string) (map[string]any, bool) {
	out := make(map[string]any, len(schemas))
	for name, v := range schemas {
		item, ok := in.value(v, open)
		if !ok {
			return nil, false
		}
		out[name] = item
	}
	return out, true
}

func (in *inliner) value(v any, open []string) (any, bool) {
	switch val := v.(type) {
	case map[string]any:
		return in.inline(val, open)
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			got, ok := in.value(item, open)
			if !ok {
				return nil, false
			}
			out[i] = got
		}
		return out, true
	}
	in.left--
	return v, in.left >= 0
}

// target follows a JSON pointer of the same document, such as "#/$defs/Line".
func (in *inliner) target(ref string) (map[string]any, bool) {
	pointer, local := strings.CutPrefix(ref, "#")
	if !local {
		return nil, false
	}
	pointer, err := url.PathUnescape(pointer)
	if err != nil {
		return nil, false
	}
	var at any = in.root
	if pointer != "" {
		steps, rooted := strings.CutPrefix(pointer, "/")
		if !rooted {
			return nil, false
		}
		for step := range strings.SplitSeq(steps, "/") {
			step = strings.ReplaceAll(strings.ReplaceAll(step, "~1", "/"), "~0", "~")
			switch node := at.(type) {
			case map[string]any:
				at = node[step]
			case []any:
				i, err := strconv.Atoi(step)
				if err != nil || i < 0 || i >= len(node) {
					return nil, false
				}
				at = node[i]
			default:
				return nil, false
			}
		}
	}
	found, ok := at.(map[string]any)
	return found, ok
}
