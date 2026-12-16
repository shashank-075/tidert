package expr

import (
	"errors"
	"fmt"
	"strings"
)

func (e *Engine) ResolveString(s string) (string, error) {
	return e.ResolveStringIn(s, "")
}

func (e *Engine) ResolveStringIn(s, field string) (string, error) {
	return e.resolveDepth(s, 0, false, field)
}

// Content pulled in from these is prose (a prompt or skill file),
// not config - a `{{secret.X}}` found inside it is documentation, not a
// real requirement. `include` stays non-opaque: a fragment is real config.
var opaqueRefNamespaces = map[string]struct{}{
	"prompt": {},
	"skill":  {},
}

func (e *Engine) resolveDepth(s string, depth int, opaque bool, field string) (string, error) {
	if depth >= e.maxDepth {
		return "", fmt.Errorf("placeholder resolution exceeded max depth %d (cycle?)", e.maxDepth)
	}
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	var b strings.Builder
	i := 0
	for i < len(s) {
		open := strings.Index(s[i:], "{{")
		if open < 0 {
			b.WriteString(s[i:])
			break
		}
		b.WriteString(s[i : i+open])
		close := strings.Index(s[i+open+2:], "}}")
		if close < 0 {
			return "", fmt.Errorf("unterminated placeholder at offset %d", i+open)
		}
		body := s[i+open+2 : i+open+2+close]
		original := s[i+open : i+open+2+close+2]
		if runtimeBlockTag(body) {
			b.WriteString(original)
			i += open + 2 + close + 2
			continue
		}
		expr, err := Parse(body)
		if err != nil {
			if depth > 0 {
				b.WriteString(original)
				i += open + 2 + close + 2
				continue
			}
			return "", fmt.Errorf("{{%s}}: %w", body, err)
		}
		if !opaque {
			e.reportRefs(expr, field)
		}
		val, err := e.Eval(expr)
		if err != nil {
			if depth > 0 {
				b.WriteString(original)
				i += open + 2 + close + 2
				continue
			}
			if errors.Is(err, ErrUnresolved) {
				return "", fmt.Errorf("{{%s}}: %w", body, err)
			}
			return "", fmt.Errorf("{{%s}}: %w", body, err)
		}
		if val == original {
			b.WriteString(val)
		} else {
			resolved, err := e.resolveDepth(val, depth+1, opaque || refIsOpaque(expr), field)
			if err != nil {
				return "", err
			}
			b.WriteString(resolved)
		}
		i += open + 2 + close + 2
	}
	return b.String(), nil
}

func refIsOpaque(x Expr) bool {
	ref, ok := x.(Ref)
	if !ok {
		return false
	}
	_, opaque := opaqueRefNamespaces[ref.Namespace]
	return opaque
}

func runtimeBlockTag(body string) bool {
	t := strings.TrimSpace(body)
	if t == "else" || t == "/if" {
		return true
	}
	if rest, ok := strings.CutPrefix(t, "#if "); ok {
		head, _, _ := strings.Cut(strings.TrimSpace(rest), ".")
		return isRuntimeNamespace(head)
	}
	return false
}
