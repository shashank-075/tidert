package dispatch

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// Smaller models often send scalars as strings ("preview": "true"). A module
// decoding into a typed struct rejects that before doing anything; we read the
// failing field from the decoder's message, convert it, and call once more.
var reTypeMismatch = regexp.MustCompile(`cannot unmarshal (string|number|bool) into Go (?:struct field|value) (?:[A-Za-z0-9_]*\.)?([A-Za-z0-9_.]+) of type (\S+)`)

// fixArgType converts, in place, the argument the decoder complained about.
// It returns false when the message is not a type mismatch it can repair.
func fixArgType(args map[string]any, errMsg string) bool {
	m := reTypeMismatch.FindStringSubmatch(errMsg)
	if m == nil || args == nil {
		return false
	}
	path := strings.Split(m[2], ".")
	parent := args
	for _, k := range path[:len(path)-1] {
		next, ok := parent[k].(map[string]any)
		if !ok {
			return false
		}
		parent = next
	}
	key := path[len(path)-1]
	v, ok := parent[key]
	if !ok {
		return false
	}
	want := m[3]
	switch {
	case want == "bool":
		s, ok := v.(string)
		if !ok {
			return false
		}
		b, err := strconv.ParseBool(strings.TrimSpace(s))
		if err != nil {
			return false
		}
		parent[key] = b
	case strings.HasPrefix(want, "int"), strings.HasPrefix(want, "uint"), strings.HasPrefix(want, "float"):
		s, ok := v.(string)
		if !ok {
			return false
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return false
		}
		parent[key] = f
	case want == "string":
		switch t := v.(type) {
		case float64:
			parent[key] = strconv.FormatFloat(t, 'f', -1, 64)
		case json.Number:
			parent[key] = t.String()
		case bool:
			parent[key] = strconv.FormatBool(t)
		default:
			return false
		}
	case strings.HasPrefix(want, "map["), strings.HasPrefix(want, "[]"):
		// An object or a list sent as JSON text: "args": "{\"q\": 1}".
		s, ok := v.(string)
		if !ok {
			return false
		}
		var decoded any
		if err := json.Unmarshal([]byte(strings.TrimSpace(s)), &decoded); err != nil {
			return false
		}
		switch decoded.(type) {
		case map[string]any:
			if !strings.HasPrefix(want, "map[") {
				return false
			}
		case []any:
			if !strings.HasPrefix(want, "[]") {
				return false
			}
		default:
			return false
		}
		parent[key] = decoded
	default:
		return false
	}
	return true
}
