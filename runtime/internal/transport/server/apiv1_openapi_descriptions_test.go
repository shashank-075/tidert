package server

import (
	"encoding/json"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var v1UndescribedAt map[string][]string

func v1Undescribed() []string {
	spec := v1Spec()
	components, _ := spec["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	described := func(field map[string]any) bool {
		if d, _ := field["description"].(string); strings.TrimSpace(d) != "" {
			return true
		}
		if ref, _ := field["$ref"].(string); strings.HasPrefix(ref, "#/components/schemas/") {
			target, _ := schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
			d, _ := target["description"].(string)
			return strings.TrimSpace(d) != ""
		}
		return false
	}
	seen := map[string]bool{}
	where := map[string][]string{}
	var walk func(at string, keys []string, v any)
	walk = func(at string, keys []string, v any) {
		switch x := v.(type) {
		case map[string]any:
			if props, ok := x["properties"].(map[string]any); ok {
				for name, raw := range props {
					field, _ := raw.(map[string]any)
					if field != nil && !described(field) {
						seen[at+"."+name] = true
						where[at+"."+name] = append(append(append([]string{}, keys...), "properties"), name)
					}
				}
			}
			if params, ok := x["parameters"].([]any); ok {
				for _, raw := range params {
					p, _ := raw.(map[string]any)
					if p == nil || p["$ref"] != nil {
						continue
					}
					if d, _ := p["description"].(string); strings.TrimSpace(d) == "" {
						name, _ := p["name"].(string)
						seen[at+" parameter "+name] = true
						where[at+" parameter "+name] = append(append(append([]string{}, keys...), "parameters"), "name="+name)
					}
				}
			}
			for k, sub := range x {
				walk(at+"/"+k, append(append([]string{}, keys...), k), sub)
			}
		case []any:
			for i, sub := range x {
				walk(at, append(append([]string{}, keys...), "#"+strconv.Itoa(i)), sub)
			}
		}
	}
	for name, s := range schemas {
		walk(name, []string{"components", "schemas", name}, s)
	}
	if paths, ok := spec["paths"].(map[string]any); ok {
		for p, ops := range paths {
			walk(p, []string{"paths", p}, ops)
		}
	}
	v1UndescribedAt = where
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestV1OpenAPI_EveryFieldSaysWhatItIs(t *testing.T) {
	missing := v1Undescribed()
	if dump := os.Getenv("TIDERT_DUMP_V1_UNDESCRIBED"); dump != "" {
		raw, _ := json.MarshalIndent(v1UndescribedAt, "", " ")
		_ = os.WriteFile(dump, raw, 0o644)
	}
	for _, m := range missing {
		t.Errorf("%s has no description in openapi/v1.yaml", m)
	}
}
