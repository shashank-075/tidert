package schema

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

type fieldUse struct {
	typ   reflect.Type
	paths []string
}

func yamlName(f reflect.StructField) (string, bool) {
	tag := f.Tag.Get("yaml")
	if tag == "-" {
		return "", false
	}
	parts := strings.Split(tag, ",")
	for _, p := range parts[1:] {
		if p == "inline" {
			return "", true
		}
	}
	if parts[0] == "" {
		return "", false
	}
	return parts[0], true
}

func structOf(t reflect.Type) (reflect.Type, string) {
	suffix := ""
	for {
		switch t.Kind() {
		case reflect.Ptr:
			t = t.Elem()
		case reflect.Slice, reflect.Array:
			suffix += "[]"
			t = t.Elem()
		case reflect.Map:
			suffix += ".<name>"
			t = t.Elem()
		default:
			if t.Kind() == reflect.Struct {
				return t, suffix
			}
			return nil, suffix
		}
	}
}

func appFields(t reflect.Type) []reflect.StructField {
	var out []reflect.StructField
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, ok := yamlName(f)
		if !ok {
			continue
		}
		if name == "" {
			if st, _ := structOf(f.Type); st != nil {
				out = append(out, appFields(st)...)
			}
			continue
		}
		out = append(out, f)
	}
	return out
}

func walkApp(root reflect.Type) map[reflect.Type]*fieldUse {
	uses := map[reflect.Type]*fieldUse{}
	var visit func(t reflect.Type, path string, above map[reflect.Type]bool)
	visit = func(t reflect.Type, path string, above map[reflect.Type]bool) {
		u, ok := uses[t]
		if !ok {
			u = &fieldUse{typ: t}
			uses[t] = u
		}
		if path != "" {
			u.paths = append(u.paths, path)
		}
		if above[t] {
			return
		}
		above[t] = true
		defer delete(above, t)
		for _, f := range appFields(t) {
			name, _ := yamlName(f)
			p := name
			if path != "" {
				p = path + "." + name
			}
			if st, suffix := structOf(f.Type); st != nil {
				visit(st, p+suffix, above)
			}
		}
	}
	visit(root, "", map[reflect.Type]bool{})
	return uses
}

var placeholder = regexp.MustCompile(`<[^>` + "`" + `]+>`)

func TestEveryAppFieldIsInTheReference(t *testing.T) {
	page := filepath.Join("..", "..", "..", "..", "..", "docs-site", "docs", "language", "app-yaml-reference.md")
	raw, err := os.ReadFile(page)
	if err != nil {
		t.Skipf("reference page not found: %v", err)
	}
	doc := placeholder.ReplaceAllString(string(raw), "<name>")
	documented := func(p string) bool {
		for _, end := range []string{"`", "[", "."} {
			if strings.Contains(doc, "`"+p+end) {
				return true
			}
		}
		return false
	}
	uses := walkApp(reflect.TypeOf(AppDefinition{}))
	total := 0
	var missing []string
	for typ, u := range uses {
		if typ == reflect.TypeOf(AppDefinition{}) {
			u.paths = []string{""}
		}
		for _, f := range appFields(typ) {
			total++
			name, _ := yamlName(f)
			ok := false
			for _, head := range u.paths {
				p := name
				if head != "" {
					p = head + "." + name
				}
				if documented(p) {
					ok = true
					break
				}
			}
			if !ok {
				where := name
				if len(u.paths) > 0 && u.paths[0] != "" {
					where = u.paths[0] + "." + name
				}
				missing = append(missing, where)
			}
		}
	}
	if total < 400 {
		t.Fatalf("found only %d fields: the walk is broken", total)
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Errorf("%s is a field of app.yaml but %s does not describe it", m, page)
	}
}
