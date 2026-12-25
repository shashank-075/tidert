package server

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var v1StatusNames = map[string]int{
	"StatusBadRequest": http.StatusBadRequest, "StatusUnauthorized": http.StatusUnauthorized, "StatusPaymentRequired": http.StatusPaymentRequired,
	"StatusForbidden": http.StatusForbidden, "StatusNotFound": http.StatusNotFound, "StatusMethodNotAllowed": http.StatusMethodNotAllowed,
	"StatusNotAcceptable": http.StatusNotAcceptable, "StatusRequestTimeout": http.StatusRequestTimeout, "StatusConflict": http.StatusConflict,
	"StatusGone": http.StatusGone, "StatusLengthRequired": http.StatusLengthRequired, "StatusPreconditionFailed": http.StatusPreconditionFailed,
	"StatusRequestEntityTooLarge": http.StatusRequestEntityTooLarge, "StatusUnsupportedMediaType": http.StatusUnsupportedMediaType,
	"StatusRequestedRangeNotSatisfiable": http.StatusRequestedRangeNotSatisfiable, "StatusUnprocessableEntity": http.StatusUnprocessableEntity,
	"StatusLocked": http.StatusLocked, "StatusFailedDependency": http.StatusFailedDependency, "StatusTooEarly": http.StatusTooEarly,
	"StatusPreconditionRequired": http.StatusPreconditionRequired, "StatusTooManyRequests": http.StatusTooManyRequests,
	"StatusRequestHeaderFieldsTooLarge": http.StatusRequestHeaderFieldsTooLarge, "StatusInternalServerError": http.StatusInternalServerError,
	"StatusNotImplemented": http.StatusNotImplemented, "StatusBadGateway": http.StatusBadGateway, "StatusServiceUnavailable": http.StatusServiceUnavailable,
	"StatusGatewayTimeout": http.StatusGatewayTimeout, "StatusInsufficientStorage": http.StatusInsufficientStorage,
}

type v1ErrorFacts struct {
	Codes   map[string]map[string]bool
	Relays  bool
	Unknown []string
}

type v1CodeGraph struct {
	fset    *token.FileSet
	funcs   map[string][]*ast.FuncDecl
	imports map[string]bool
}

func v1LoadCodeGraph(t *testing.T) *v1CodeGraph {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	g := &v1CodeGraph{fset: fset, funcs: map[string][]*ast.FuncDecl{}, imports: map[string]bool{}}
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, n, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range f.Imports {
			p, _ := strconv.Unquote(im.Path.Value)
			name := p[strings.LastIndex(p, "/")+1:]
			if im.Name != nil {
				name = im.Name.Name
			}
			g.imports[name] = true
		}
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil {
				g.funcs[fd.Name.Name] = append(g.funcs[fd.Name.Name], fd)
			}
		}
	}
	return g
}

func (g *v1CodeGraph) add(f *v1ErrorFacts, status int, code string) {
	upstream := (status == http.StatusBadGateway || status == http.StatusGatewayTimeout) && code != ""
	if status >= 500 && status != http.StatusServiceUnavailable && !upstream {
		code = "internal_error"
	}
	if status == http.StatusServiceUnavailable && code == "" {
		code = "unavailable"
	}
	s := strconv.Itoa(status)
	if f.Codes[s] == nil {
		f.Codes[s] = map[string]bool{}
	}
	f.Codes[s][code] = true
}

func (g *v1CodeGraph) direct(fd *ast.FuncDecl) (*v1ErrorFacts, []string) {
	f := &v1ErrorFacts{Codes: map[string]map[string]bool{}}
	var calls []string
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			if id, ok := x.Type.(*ast.Ident); !ok || id.Name != "v1Problem" {
				return true
			}
			var statuses []int
			code, codeKnown := "", true
			hasCode := false
			for _, el := range x.Elts {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, _ := kv.Key.(*ast.Ident)
				if key == nil {
					continue
				}
				switch key.Name {
				case "Status":
					statuses = g.statusesOf(kv.Value)
				case "Code":
					hasCode = true
					if lit, ok := kv.Value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						code, _ = strconv.Unquote(lit.Value)
					} else {
						codeKnown = false
					}
				}
			}
			if len(statuses) == 0 {
				f.Unknown = append(f.Unknown, g.fset.Position(x.Pos()).String()+" status")
				return true
			}
			for _, status := range statuses {
				if !hasCode && status < 500 && status != http.StatusServiceUnavailable {
					f.Unknown = append(f.Unknown, g.fset.Position(x.Pos()).String()+" no code")
					continue
				}
				if !codeKnown && status < 500 {
					f.Unknown = append(f.Unknown, g.fset.Position(x.Pos()).String()+" code")
					continue
				}
				g.add(f, status, code)
			}
		case *ast.CallExpr:
			name := ""
			switch fn := x.Fun.(type) {
			case *ast.Ident:
				name = fn.Name
			case *ast.SelectorExpr:
				name = fn.Sel.Name
			}
			switch name {
			case "v1Invalid":
				g.add(f, http.StatusUnprocessableEntity, "invalid_request")
			case "v1Relay":
				f.Relays = true
			}
		}
		return true
	})
	locals := v1LocalNames(fd)
	recv, recvType := v1Receiver(fd)
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			id, isIdent := x.X.(*ast.Ident)
			if isIdent && g.imports[id.Name] && !locals[id.Name] {
				return false
			}
			name := x.Sel.Name
			switch {
			case isIdent && recv != "" && id.Name == recv:
				for _, m := range g.funcs[name] {
					if _, t := v1Receiver(m); t == recvType {
						calls = append(calls, name)
						break
					}
				}
			case !ast.IsExported(name):
				for _, m := range g.funcs[name] {
					if m.Recv != nil {
						calls = append(calls, name)
						break
					}
				}
			}
			ast.Inspect(x.X, func(m ast.Node) bool {
				if sel, ok := m.(*ast.SelectorExpr); ok && sel != x {
					return true
				}
				if id, ok := m.(*ast.Ident); ok && !locals[id.Name] && g.isFunc(id.Name) {
					calls = append(calls, id.Name)
				}
				return true
			})
			return false
		case *ast.Ident:
			if !locals[x.Name] && x.Name != fd.Name.Name && g.isFunc(x.Name) {
				calls = append(calls, x.Name)
			}
		}
		return true
	})
	return f, calls
}

func (g *v1CodeGraph) statusesOf(e ast.Expr) []int {
	switch v := e.(type) {
	case *ast.SelectorExpr:
		if st, ok := v1StatusNames[v.Sel.Name]; ok {
			return []int{st}
		}
	case *ast.BasicLit:
		if st, err := strconv.Atoi(v.Value); err == nil {
			return []int{st}
		}
	case *ast.CallExpr:
		id, ok := v.Fun.(*ast.Ident)
		if !ok {
			return nil
		}
		var out []int
		for _, fd := range g.funcs[id.Name] {
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
					sts := g.statusesOf(ret.Results[0])
					if sts == nil {
						out = append(out, 0)
					}
					out = append(out, sts...)
				}
				return true
			})
		}
		if slices.Contains(out, 0) {
			return nil
		}
		return out
	}
	return nil
}

func (g *v1CodeGraph) isFunc(name string) bool {
	for _, fd := range g.funcs[name] {
		if fd.Recv == nil {
			return true
		}
	}
	return false
}

func v1Receiver(fd *ast.FuncDecl) (string, string) {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return "", ""
	}
	f := fd.Recv.List[0]
	t := f.Type
	if st, ok := t.(*ast.StarExpr); ok {
		t = st.X
	}
	if ix, ok := t.(*ast.IndexExpr); ok {
		t = ix.X
	}
	name := ""
	if id, ok := t.(*ast.Ident); ok {
		name = id.Name
	}
	if len(f.Names) == 0 {
		return "", name
	}
	return f.Names[0].Name, name
}

func v1LocalNames(fd *ast.FuncDecl) map[string]bool {
	out := map[string]bool{}
	fields := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, f := range fl.List {
			for _, n := range f.Names {
				out[n.Name] = true
			}
		}
	}
	fields(fd.Recv)
	fields(fd.Type.Params)
	fields(fd.Type.Results)
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if x.Tok == token.DEFINE {
				for _, l := range x.Lhs {
					if id, ok := l.(*ast.Ident); ok {
						out[id.Name] = true
					}
				}
			}
		case *ast.ValueSpec:
			for _, id := range x.Names {
				out[id.Name] = true
			}
		case *ast.RangeStmt:
			for _, e := range []ast.Expr{x.Key, x.Value} {
				if id, ok := e.(*ast.Ident); ok {
					out[id.Name] = true
				}
			}
		case *ast.FuncLit:
			fields(x.Type.Params)
			fields(x.Type.Results)
		}
		return true
	})
	return out
}

func (g *v1CodeGraph) reach(name string) *v1ErrorFacts {
	out := &v1ErrorFacts{Codes: map[string]map[string]bool{}}
	seen := map[string]bool{}
	stack := []string{name}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[n] || v1ErrorGraphStops[n] {
			continue
		}
		seen[n] = true
		for _, fd := range g.funcs[n] {
			f, calls := g.direct(fd)
			for s, codes := range f.Codes {
				for c := range codes {
					st, _ := strconv.Atoi(s)
					g.add(out, st, c)
				}
			}
			out.Relays = out.Relays || f.Relays
			out.Unknown = append(out.Unknown, f.Unknown...)
			stack = append(stack, calls...)
		}
	}
	return out
}

var v1ErrorGraphStops = map[string]bool{"v1Fail": true, "v1Relay": true, "v1Invalid": true}

func (g *v1CodeGraph) routes(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, mount := range []string{"mountAPIv1", "mountAPIv1Knowledge"} {
		for _, fd := range g.funcs[mount] {
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 2 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				method := strings.ToUpper(sel.Sel.Name)
				switch method {
				case "GET", "POST", "PUT", "PATCH", "DELETE":
				default:
					return true
				}
				lit, ok := call.Args[0].(*ast.BasicLit)
				if !ok {
					return true
				}
				path, _ := strconv.Unquote(lit.Value)
				h, ok := call.Args[1].(*ast.SelectorExpr)
				if !ok {
					return true
				}
				out[method+" /v1"+path] = h.Sel.Name
				return true
			})
		}
	}
	if len(out) == 0 {
		t.Fatal("no /v1 route found in mountAPIv1")
	}
	return out
}

func v1RouteKey(op string) string {
	parts := strings.Split(op, "/")
	for i, p := range parts {
		if strings.HasPrefix(p, "{") {
			parts[i] = "{}"
		}
	}
	return strings.Join(parts, "/")
}

var v1Middlewares = []string{"v1Entry", "v1Auth", "hostUserGuard", "v1Guard", "v1Limit", "v1Idempotency"}

func v1SpecCommonErrors() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	comps, _ := v1Spec()["components"].(map[string]any)
	resps, _ := comps["responses"].(map[string]any)
	errResp, _ := resps["Error"].(map[string]any)
	byStatus, _ := errResp["x-common-errors"].(map[string]any)
	for status, raw := range byStatus {
		for _, c := range v1SpecList(raw) {
			if out[status] == nil {
				out[status] = map[string]bool{}
			}
			out[status][c] = true
		}
	}
	return out
}

func v1SpecList(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			out = append(out, fmt.Sprint(e))
		}
		return out
	}
	return nil
}

func v1SpecRelays() map[string]bool {
	out := map[string]bool{}
	for path, item := range v1OpenAPIPaths() {
		for method, raw := range item {
			op, _ := raw.(map[string]any)
			responses, _ := op["responses"].(map[string]any)
			def, _ := responses["default"].(map[string]any)
			if def["x-relays-errors"] == true {
				out[v1RouteKey(strings.ToUpper(method)+" "+path)] = true
			}
		}
	}
	return out
}

func v1SpecCatalog() map[string]bool {
	out := map[string]bool{}
	comps, _ := v1Spec()["components"].(map[string]any)
	resps, _ := comps["responses"].(map[string]any)
	errResp, _ := resps["Error"].(map[string]any)
	cat, _ := errResp["x-error-catalog"].(map[string]any)
	for c := range cat {
		out[c] = true
	}
	return out
}

func v1SpecErrorCodes() map[string]map[string]map[string]bool {
	out := map[string]map[string]map[string]bool{}
	for path, item := range v1OpenAPIPaths() {
		for method, raw := range item {
			op, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			codes := map[string]map[string]bool{}
			responses, _ := op["responses"].(map[string]any)
			for status, rawResp := range responses {
				resp, _ := rawResp.(map[string]any)
				for _, c := range v1SpecList(resp["x-error-codes"]) {
					if codes[status] == nil {
						codes[status] = map[string]bool{}
					}
					codes[status][c] = true
				}
			}
			out[v1RouteKey(strings.ToUpper(method)+" "+path)] = codes
		}
	}
	return out
}

func TestV1OpenAPI_EveryErrorARouteCanSendIsDescribed(t *testing.T) {
	g := v1LoadCodeGraph(t)
	routes := g.routes(t)
	spec := v1SpecErrorCodes()
	var missing, unknown []string
	dump := map[string]*v1ErrorFacts{}
	common := &v1ErrorFacts{Codes: map[string]map[string]bool{}}
	for _, mw := range v1Middlewares {
		f := g.reach(mw)
		for s, codes := range f.Codes {
			for c := range codes {
				st, _ := strconv.Atoi(s)
				g.add(common, st, c)
			}
		}
		unknown = append(unknown, f.Unknown...)
	}
	g.add(common, http.StatusNotFound, "not_found")
	g.add(common, http.StatusMethodNotAllowed, "method_not_allowed")
	dump["* (every route)"] = common
	declaredCommon := v1SpecCommonErrors()
	relays := v1SpecRelays()
	sent := map[string]bool{}
	for status, codes := range common.Codes {
		for c := range codes {
			if !declaredCommon[status][c] {
				missing = append(missing, fmt.Sprintf("every route: %s %s (components.responses.Error.x-common-errors)", status, c))
			}
		}
	}
	for op, handler := range routes {
		facts := g.reach(handler)
		dump[op] = facts
		for _, u := range facts.Unknown {
			unknown = append(unknown, op+": "+u)
		}
		declared := spec[v1RouteKey(op)]
		if declared == nil {
			missing = append(missing, op+": not in the spec")
			continue
		}
		for status, codes := range facts.Codes {
			for c := range codes {
				sent[c] = true
				if !declared[status][c] && !common.Codes[status][c] {
					missing = append(missing, fmt.Sprintf("%s: %s %s", op, status, c))
				}
			}
		}
		for status, codes := range declared {
			for c := range codes {
				if !facts.Codes[status][c] {
					missing = append(missing, fmt.Sprintf("%s: %s %s is described, but the route never sends it", op, status, c))
				}
				if common.Codes[status][c] {
					missing = append(missing, fmt.Sprintf("%s: %s %s is sent by every route: keep it in x-common-errors only", op, status, c))
				}
			}
		}
		if facts.Relays != relays[v1RouteKey(op)] {
			missing = append(missing, fmt.Sprintf("%s: passes on the engine's errors: %v, x-relays-errors says %v", op, facts.Relays, relays[v1RouteKey(op)]))
		}
	}
	for _, codes := range common.Codes {
		for c := range codes {
			sent[c] = true
		}
	}
	for status, codes := range declaredCommon {
		for c := range codes {
			if !common.Codes[status][c] {
				missing = append(missing, fmt.Sprintf("every route: %s %s is described, but no route sends it", status, c))
			}
		}
	}
	catalog := v1SpecCatalog()
	for c := range sent {
		if !catalog[c] {
			missing = append(missing, "x-error-catalog does not explain "+c)
		}
	}
	for c := range catalog {
		if !sent[c] {
			missing = append(missing, "x-error-catalog explains "+c+", which no route sends")
		}
	}
	if path := os.Getenv("TIDERT_DUMP_V1_ERRORS"); path != "" {
		var b strings.Builder
		ops := make([]string, 0, len(dump))
		for op := range dump {
			ops = append(ops, op)
		}
		sort.Strings(ops)
		for _, op := range ops {
			f := dump[op]
			statuses := make([]string, 0, len(f.Codes))
			for s := range f.Codes {
				statuses = append(statuses, s)
			}
			sort.Strings(statuses)
			for _, s := range statuses {
				codes := make([]string, 0, len(f.Codes[s]))
				for c := range f.Codes[s] {
					codes = append(codes, c)
				}
				sort.Strings(codes)
				fmt.Fprintf(&b, "%s\t%s\t%s\n", op, s, strings.Join(codes, ","))
			}
			if f.Relays {
				fmt.Fprintf(&b, "%s\trelay\t\n", op)
			}
		}
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(unknown)
	sort.Strings(missing)
	if len(unknown) > 0 {
		t.Errorf("errors whose status or code is not written in the code, so no description can name them:\n%s", strings.Join(unknown, "\n"))
	}
	if len(missing) > 0 {
		t.Errorf("errors a route can send that its description does not name (responses.<status>.x-error-codes):\n%s", strings.Join(missing, "\n"))
	}
}
