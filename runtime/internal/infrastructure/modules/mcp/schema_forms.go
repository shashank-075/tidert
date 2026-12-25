package mcp

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// inputSchema is what the top of a tool's input says about its parameters.
type inputSchema struct {
	Properties map[string]map[string]any `json:"properties"`
	Required   []string                  `json:"required"`
	AnyOf      []map[string]any          `json:"anyOf"`
	OneOf      []map[string]any          `json:"oneOf"`
	AllOf      []map[string]any          `json:"allOf"`
}

func (s *inputSchema) composed() bool { return len(s.AnyOf)+len(s.OneOf)+len(s.AllOf) > 0 }

// form is one way to call a tool: its parameters, and those it cannot do without.
type form struct {
	properties map[string]map[string]any
	required   map[string]bool
}

// flatten gives one list of parameters to a tool that has several forms, such as one per action. The model APIs refuse
// a choice at the top of a tool's input, so each parameter says itself which forms take it.
func (s *inputSchema) flatten(root map[string]any) {
	base := form{properties: maps.Clone(s.Properties), required: map[string]bool{}}
	if base.properties == nil {
		base.properties = map[string]map[string]any{}
	}
	for _, name := range s.Required {
		base.required[name] = true
	}
	for _, part := range s.AllOf {
		if f, ok := formOf(root, part); ok {
			maps.Copy(base.properties, f.properties)
			maps.Copy(base.required, f.required)
		}
	}
	var forms []form
	for _, part := range slices.Concat(s.AnyOf, s.OneOf) {
		if f, ok := formOf(root, part); ok {
			forms = append(forms, f)
		}
	}
	chooser := chooserOf(forms)
	for _, name := range namesOf(forms) {
		var kinds []map[string]any
		var takes, needs []any
		in, needed := 0, 0
		for _, f := range forms {
			p, has := f.properties[name]
			if !has {
				continue
			}
			in++
			if !slices.ContainsFunc(kinds, func(k map[string]any) bool { return reflect.DeepEqual(k, p) }) {
				kinds = append(kinds, p)
			}
			takes = append(takes, valuesOf(f.properties[chooser])...)
			if f.required[name] {
				needed++
				needs = append(needs, valuesOf(f.properties[chooser])...)
			}
		}
		p := oneSchema(kinds)
		switch {
		case needed == len(forms):
			base.required[name] = true
		case chooser == "" || name == chooser:
		case in == needed:
			p = noted(p, "Required with "+chooser+" "+quoted(needs)+", not used otherwise.")
		case in < len(forms) && needed > 0:
			p = noted(p, "Only with "+chooser+" "+quoted(takes)+"; required with "+quoted(needs)+".")
		case in < len(forms):
			p = noted(p, "Only with "+chooser+" "+quoted(takes)+".")
		case needed > 0:
			p = noted(p, "Required with "+chooser+" "+quoted(needs)+".")
		}
		if _, common := base.properties[name]; !common {
			base.properties[name] = p
		}
	}
	s.Properties = base.properties
	s.Required = slices.Sorted(maps.Keys(base.required))
}

func formOf(root, part map[string]any) (form, bool) {
	if hasReference(part) {
		whole, ok := (&inliner{root: root, left: maxInlinedNodes}).inline(part, nil)
		if !ok {
			return form{}, false
		}
		part = whole
	}
	f := form{properties: map[string]map[string]any{}, required: map[string]bool{}}
	properties, _ := part["properties"].(map[string]any)
	for name, v := range properties {
		if p, ok := v.(map[string]any); ok {
			f.properties[name] = p
		}
	}
	for _, name := range list(part["required"]) {
		f.required[text(name)] = true
	}
	return f, true
}

func namesOf(forms []form) []string {
	names := map[string]bool{}
	for _, f := range forms {
		for name := range f.properties {
			names[name] = true
		}
	}
	return slices.Sorted(maps.Keys(names))
}

// chooserOf finds the parameter whose value picks the form: every form fixes it, each to its own values.
func chooserOf(forms []form) string {
	if len(forms) < 2 {
		return ""
	}
	for _, name := range namesOf(forms) {
		var all []any
		distinct := true
		for _, f := range forms {
			values := valuesOf(f.properties[name])
			distinct = distinct && f.required[name] && len(values) > 0 &&
				!slices.ContainsFunc(values, func(v any) bool { return contains(all, v) })
			all = append(all, values...)
		}
		if distinct {
			return name
		}
	}
	return ""
}

func valuesOf(p map[string]any) []any {
	if v, fixed := p["const"]; fixed {
		return []any{v}
	}
	return list(p["enum"])
}

func contains(values []any, v any) bool {
	return slices.ContainsFunc(values, func(have any) bool { return reflect.DeepEqual(have, v) })
}

// oneSchema joins the schemas a parameter has in several forms.
func oneSchema(kinds []map[string]any) map[string]any {
	if len(kinds) == 1 {
		return kinds[0]
	}
	var values []any
	var said []string
	for _, k := range kinds {
		fixed := valuesOf(k)
		if len(fixed) == 0 || !reflect.DeepEqual(k["type"], kinds[0]["type"]) {
			values = nil
			break
		}
		for _, v := range fixed {
			if !contains(values, v) {
				values = append(values, v)
			}
		}
		if d := text(k["description"]); d != "" && !slices.Contains(said, d) {
			said = append(said, d)
		}
	}
	if values == nil {
		choices := make([]any, 0, len(kinds))
		for _, k := range kinds {
			choices = append(choices, k)
		}
		return map[string]any{"anyOf": choices}
	}
	out := map[string]any{"enum": values}
	if kinds[0]["type"] != nil {
		out["type"] = kinds[0]["type"]
	}
	if len(said) > 0 {
		out["description"] = strings.Join(said, " ")
	}
	return out
}

func noted(p map[string]any, note string) map[string]any {
	p = maps.Clone(p)
	if p == nil {
		p = map[string]any{}
	}
	p["description"] = strings.TrimSpace(text(p["description"]) + " " + note)
	return p
}

func quoted(values []any) string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if raw, err := json.Marshal(v); err == nil && !slices.Contains(out, string(raw)) {
			out = append(out, string(raw))
		}
	}
	return strings.Join(out, ", ")
}
