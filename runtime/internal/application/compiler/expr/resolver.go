package expr

import (
	"errors"
	"fmt"
	"strings"
)

func passthrough(x Ref) string {
	out := x.Namespace + "." + strings.Join(x.Path, ".")
	for _, f := range x.Filters {
		out += " | " + f
	}
	return "{{" + out + "}}"
}

var ErrUnresolved = errors.New("unresolved")

type Resolver interface {
	Resolve(path []string) (string, error)
}

type ResolverFunc func(path []string) (string, error)

func (f ResolverFunc) Resolve(path []string) (string, error) { return f(path) }

type IncludeResolver interface {
	ResolveInclude(path string) (string, error)
}

type Engine struct {
	namespaces  map[string]Resolver
	include     IncludeResolver
	maxDepth    int
	passthrough map[string]struct{}
	refs        []RefUse
}

func NewEngine() *Engine {
	return &Engine{namespaces: map[string]Resolver{}, maxDepth: 10, passthrough: map[string]struct{}{}}
}

// RefUse is a `{{namespace.name}}` reference found outside opaque
// (prompt/skill/behavior) content - see opaqueRefNamespaces in scanner.go.
type RefUse struct {
	Namespace string
	Name      string
	Field     string
}

func (e *Engine) Refs() []RefUse { return e.refs }

func (e *Engine) reportRefs(x Expr, field string) {
	switch v := x.(type) {
	case Ref:
		if (v.Namespace != "secret" && v.Namespace != "env") || len(v.Path) == 0 {
			return
		}
		e.refs = append(e.refs, RefUse{Namespace: v.Namespace, Name: v.Path[0], Field: field})
	case Fallback:
		for _, alt := range v.Alternatives {
			e.reportRefs(alt, field)
		}
	}
}

func (e *Engine) AddPassthrough(ns ...string) {
	if e.passthrough == nil {
		e.passthrough = map[string]struct{}{}
	}
	for _, n := range ns {
		e.passthrough[n] = struct{}{}
	}
}

func (e *Engine) Register(namespace string, r Resolver) { e.namespaces[namespace] = r }

func (e *Engine) SetIncludeResolver(r IncludeResolver) { e.include = r }

func (e *Engine) SetMaxDepth(n int) {
	if n > 0 {
		e.maxDepth = n
	}
}

func (e *Engine) HasNamespace(ns string) bool { _, ok := e.namespaces[ns]; return ok }

func (e *Engine) KnownNamespaces() []string {
	out := make([]string, 0, len(e.namespaces))
	for k := range e.namespaces {
		out = append(out, k)
	}
	return out
}

func (e *Engine) Eval(expr Expr) (string, error) {
	switch x := expr.(type) {
	case Literal:
		return x.Value, nil
	case Ref:
		r, ok := e.namespaces[x.Namespace]
		if !ok {
			if isRuntimeNamespace(x.Namespace) {
				return passthrough(x), nil
			}
			if _, pt := e.passthrough[x.Namespace]; pt {
				return passthrough(x), nil
			}
			return "", fmt.Errorf("unknown namespace %q", x.Namespace)
		}
		v, err := r.Resolve(x.Path)
		if err != nil {
			return "", err
		}
		return v, nil
	case Include:
		if e.include == nil {
			return "", fmt.Errorf("include: not supported in this context")
		}
		return e.include.ResolveInclude(x.Path)
	case Fallback:
		var lastErr error
		unset := ""
		for _, alt := range x.Alternatives {
			v, err := e.Eval(alt)
			if err == nil && unsetEnv(alt, v) {
				// An unset variable is kept as written so that it shows in errors: with ?? the next alternative is used.
				if unset == "" {
					unset = v
				}
				continue
			}
			if err == nil {
				return v, nil
			}
			lastErr = err
			if !errors.Is(err, ErrUnresolved) {
				return "", err
			}
		}
		if unset != "" {
			return unset, nil
		}
		return "", lastErr
	default:
		return "", fmt.Errorf("unsupported expression type %T", expr)
	}
}

// unsetEnv reports an env reference the lenient resolver kept as written because the variable is unset or not allowed.
// Only env: a secret is also kept as written at compile time, on purpose, because each turn resolves it.
func unsetEnv(x Expr, v string) bool {
	r, ok := x.(Ref)
	return ok && r.Namespace == "env" && v == passthrough(r)
}
