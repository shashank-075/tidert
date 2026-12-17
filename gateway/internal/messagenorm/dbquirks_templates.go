package messagenorm

import (
	"errors"
	"strings"
)

// Templates for DB-driven custom rules. Each builder takes a QuirkRow
// and returns a fully-formed Rule whose Apply mutates the request in
// the configured way.
//
// New template = new builder function + a case in
// buildRuleFromTemplate(). Templates are intentionally COARSE — they
// cover the 90% case of "strip X / rename Y / add Z" without exposing
// arbitrary code execution to operators. Quirks that need novel
// logic still require a permanent rule in rules_<provider>.go.

// strip_param: delete a field from req.Params.
//
//	params: {"name": "logprobs"}
func newStripParamRule(q QuirkRow) (Rule, error) {
	name, _ := q.Params["name"].(string)
	if name == "" {
		return Rule{}, errors.New("strip_param requires non-empty params.name")
	}
	ruleName := "db_strip_param:" + name + "@" + q.ProviderSlug
	return Rule{
		Name: ruleName,
		Applies: func(req *Request) bool {
			if req.Params == nil {
				return false
			}
			_, has := req.Params[name]
			return has
		},
		Apply: func(req *Request) {
			delete(req.Params, name)
		},
	}, nil
}

// rename_param: move a value from one key to another.
//
//	params: {"from": "max_tokens", "to": "max_completion_tokens"}
//
// If `to` already exists, the existing value wins (we don't overwrite).
func newRenameParamRule(q QuirkRow) (Rule, error) {
	from, _ := q.Params["from"].(string)
	to, _ := q.Params["to"].(string)
	if from == "" || to == "" {
		return Rule{}, errors.New("rename_param requires from + to")
	}
	ruleName := "db_rename_param:" + from + "→" + to + "@" + q.ProviderSlug
	return Rule{
		Name: ruleName,
		Applies: func(req *Request) bool {
			if req.Params == nil {
				return false
			}
			_, has := req.Params[from]
			return has
		},
		Apply: func(req *Request) {
			v, ok := req.Params[from]
			if !ok {
				return
			}
			if _, alreadySet := req.Params[to]; !alreadySet {
				req.Params[to] = v
			}
			delete(req.Params, from)
		},
	}, nil
}

var forbiddenQuirkHeaders = map[string]bool{
	"authorization":       true,
	"proxy-authorization": true,
	"cookie":              true,
	"set-cookie":          true,
	"host":                true,
	"content-length":      true,
	"transfer-encoding":   true,
	"connection":          true,
	"upgrade":             true,
	"x-api-key":           true,
	"api-key":             true,
	"x-goog-api-key":      true,
	"x-real-ip":           true,
	"cf-connecting-ip":    true,
}

func isForbiddenQuirkHeader(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" || forbiddenQuirkHeaders[lower] {
		return true
	}
	for _, prefix := range []string{"x-gateway-", "x-runtime-", "x-forwarded-", "sec-"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	for i := 0; i < len(lower); i++ {
		c := lower[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return true
		}
	}
	return false
}

func newAddHeaderRule(q QuirkRow) (Rule, error) {
	name, _ := q.Params["name"].(string)
	value, _ := q.Params["value"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		return Rule{}, errors.New("add_header requires params.name")
	}
	if isForbiddenQuirkHeader(name) {
		return Rule{}, errors.New("add_header forbids protected or malformed header name")
	}
	if strings.ContainsAny(value, "\r\n\x00") {
		return Rule{}, errors.New("add_header value contains invalid control characters")
	}
	ruleName := "db_add_header:" + name + "@" + q.ProviderSlug
	return Rule{
		Name: ruleName,
		Applies: func(req *Request) bool {
			if req.Headers == nil {
				return true
			}
			_, has := req.Headers[name]
			return !has
		},
		Apply: func(req *Request) {
			if req.Headers == nil {
				req.Headers = map[string]string{}
			}
			if _, has := req.Headers[name]; !has {
				req.Headers[name] = value
			}
		},
	}, nil
}

// force_field_value: set a field on every message to a fixed value.
//
//	params: {"field": "content", "if_absent": true, "value": ""}
//
// Currently supported fields: "content".
// "if_absent" (default true): only set when the field is empty/missing.
func newForceFieldValueRule(q QuirkRow) (Rule, error) {
	field, _ := q.Params["field"].(string)
	if field != "content" {
		return Rule{}, errors.New("force_field_value: only field=content supported today")
	}
	value, _ := q.Params["value"].(string)
	ifAbsent := true
	if v, ok := q.Params["if_absent"].(bool); ok {
		ifAbsent = v
	}
	ruleName := "db_force_field:" + field + "@" + q.ProviderSlug
	return Rule{
		Name: ruleName,
		Applies: func(req *Request) bool {
			for i := range req.Messages {
				if !ifAbsent {
					return true
				}
				if req.Messages[i].Content == nil {
					return true
				}
				if s, ok := req.Messages[i].Content.(string); ok && s == "" {
					return true
				}
			}
			return false
		},
		Apply: func(req *Request) {
			for i := range req.Messages {
				if !ifAbsent {
					req.Messages[i].Content = value
					continue
				}
				if req.Messages[i].Content == nil {
					req.Messages[i].Content = value
				} else if s, ok := req.Messages[i].Content.(string); ok && s == "" {
					req.Messages[i].Content = value
				}
			}
		},
	}, nil
}

// strip_tool_call_field: remove a key from every tool_call object.
//
//	params: {"field": "index"}
func newStripToolCallFieldRule(q QuirkRow) (Rule, error) {
	field, _ := q.Params["field"].(string)
	if field == "" {
		return Rule{}, errors.New("strip_tool_call_field requires params.field")
	}
	// Defensive: refuse to strip the canonical keys (id/type/function).
	if field == "id" || field == "type" || field == "function" {
		return Rule{}, errors.New("strip_tool_call_field cannot strip canonical key: " + field)
	}
	ruleName := "db_strip_tool_call_field:" + field + "@" + q.ProviderSlug
	return Rule{
		Name: ruleName,
		Applies: func(req *Request) bool {
			for i := range req.Messages {
				for _, tc := range req.Messages[i].ToolCalls {
					if _, has := tc[field]; has {
						return true
					}
				}
			}
			return false
		},
		Apply: func(req *Request) {
			for i := range req.Messages {
				for _, tc := range req.Messages[i].ToolCalls {
					delete(tc, field)
				}
			}
		},
	}, nil
}

// stringKey is a placeholder used by template name building (avoids
// silly lint warnings when the value isn't structurally used).
var _ = strings.Contains
