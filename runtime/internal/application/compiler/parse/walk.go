package parse

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
)

var yamlUnmarshalerType = reflect.TypeOf((*yaml.Unmarshaler)(nil)).Elem()

type mappingShaper interface{ YAMLMapping() any }

var mappingShaperType = reflect.TypeOf((*mappingShaper)(nil)).Elem()

var permissiveStructs = map[string]struct{}{
	"schema.ModuleBlock":   {},
	"schema.HookCondition": {},
	"schema.HookAction":    {},
}

// Keys that are not part of the schema but have a well-known destination.
//
// Hard-failing these on "unknown field" would break an app over a key that
// never did anything, so they warn and name the block that does the job.
var redirectedFields = map[string]string{
	"runtime.project_memory": "not a runtime field. Durable project memory is a context section: " +
		"`context.sections[].builtin: memory_index` for a writable .tide/memory/ folder, " +
		"or `context.sections[].file:` to inject one fixed file",
	"runtime.scheduler": "not a runtime field. Use the `scheduler` module (tool `schedule`) " +
		"or a `cron` provider under tools.modules.channels",
	"agents.coordination": "not an agent field. Its two settings live directly on the agent: " +
		"`delegate_to` and `pool`",
}

func CheckUnknownFields(file string, node *yaml.Node, target any, path string, bag *diagnostic.Bag) {
	if node == nil || target == nil {
		return
	}
	rv := reflect.ValueOf(target)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return
		}
		rv = rv.Elem()
	}
	if path == "" {
		setSchemaRoot(rv.Type())
	}
	walk(file, node, rv, rv.Type(), path, bag)
}

func walk(file string, node *yaml.Node, rv reflect.Value, rt reflect.Type, path string, bag *diagnostic.Bag) {
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			break
		}
		rv = rv.Elem()
		rt = rv.Type()
	}
	if implementsUnmarshaler(rt) {
		if shape := mappingShape(rt); shape != nil && IsMapping(node) {
			sv := reflect.ValueOf(shape)
			walk(file, node, sv, sv.Type(), path, bag)
		}
		return
	}

	switch rt.Kind() {
	case reflect.Struct:
		walkStruct(file, node, rv, rt, path, bag)
	case reflect.Slice, reflect.Array:
		if !IsSequence(node) {
			return
		}
		elem := rt.Elem()
		for i, item := range node.Content {
			child := fmt.Sprintf("%s[%d]", path, i)
			if rv.Len() > i {
				walk(file, item, rv.Index(i), elem, child, bag)
			} else {
				walk(file, item, reflect.New(elem).Elem(), elem, child, bag)
			}
		}
	case reflect.Map:
		if !IsMapping(node) || rt.Key().Kind() != reflect.String {
			return
		}
		val := rt.Elem()
		if val.Kind() == reflect.Interface {
			return
		}
		for i := 0; i < len(node.Content)-1; i += 2 {
			k, v := node.Content[i], node.Content[i+1]
			if k.Kind != yaml.ScalarNode {
				continue
			}
			walk(file, v, reflect.New(val).Elem(), val, joinKey(path, k.Value), bag)
		}
	}
}

func walkStruct(file string, node *yaml.Node, rv reflect.Value, rt reflect.Type, path string, bag *diagnostic.Bag) {
	if node.Kind != yaml.MappingNode {
		return
	}
	fields := buildFieldIndex(rt)
	permissive := isPermissive(rt)

	for i := 0; i < len(node.Content)-1; i += 2 {
		key, val := node.Content[i], node.Content[i+1]
		if key.Kind != yaml.ScalarNode {
			continue
		}
		field, ok := fields[key.Value]
		if !ok {
			if permissive {
				continue
			}
			if why, gone := redirectedFields[redirectKey(joinKey(path, key.Value))]; gone {
				bag.Add(diagnostic.Warningf(diagnostic.CodeDeprecatedField, NodePos(file, key),
					"%s%s: %s", pathPrefix(joinKey(path, "")), key.Value, why).
					WithPath(diagnostic.LogicalPath(joinKey(path, key.Value))))
				continue
			}
			if elsewhere := formatHomes(FieldHomes(schemaRoot(), key.Value)); elsewhere != "" {
				bag.Add(diagnostic.Errorf(diagnostic.CodeUnknownField, NodePos(file, key),
					"%s%q does not belong here: it is a field of %s",
					pathPrefix(joinKey(path, "")), key.Value, elsewhere).
					WithPath(diagnostic.LogicalPath(joinKey(path, key.Value))).
					WithSuggestion(elsewhere, fmt.Sprintf("move it under %s", elsewhere)))
				continue
			}
			diag := diagnostic.Errorf(diagnostic.CodeUnknownField, NodePos(file, key),
				"%sunknown field %q", pathPrefix(joinKey(path, "")), key.Value).
				WithPath(diagnostic.LogicalPath(joinKey(path, key.Value)))
			pool := make([]string, 0, len(fields))
			for k := range fields {
				pool = append(pool, k)
			}
			if s, ok := closestMatch(key.Value, pool); ok {
				diag = diag.WithSuggestion(s, fmt.Sprintf("did you mean %q?", s))
			}
			bag.Add(diag)
			continue
		}
		walk(file, val, rv.FieldByIndex(field.Index), field.Type, joinKey(path, key.Value), bag)
	}
}

func redirectKey(path string) string {
	return indexSuffix.ReplaceAllString(path, "")
}

var indexSuffix = regexp.MustCompile(`\[\d+\]`)

func isPermissive(t reflect.Type) bool {
	pkg := t.PkgPath()
	if i := strings.LastIndex(pkg, "/"); i >= 0 {
		pkg = pkg[i+1:]
	}
	_, ok := permissiveStructs[pkg+"."+t.Name()]
	return ok
}

func buildFieldIndex(t reflect.Type) map[string]reflect.StructField {
	out := make(map[string]reflect.StructField)
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("yaml")
		if tag == "-" {
			continue
		}
		name := splitTagName(tag)
		if name == "" {
			name = lowerFirst(f.Name)
		}
		if hasFlag(tag, "inline") && f.Type.Kind() == reflect.Struct {
			for k, v := range buildFieldIndex(f.Type) {
				out[k] = v
			}
			continue
		}
		out[name] = f
	}
	return out
}

func splitTagName(tag string) string {
	for i := 0; i < len(tag); i++ {
		if tag[i] == ',' {
			return tag[:i]
		}
	}
	return tag
}

func hasFlag(tag, flag string) bool {
	for i := 0; i < len(tag); {
		j := i
		for j < len(tag) && tag[j] != ',' {
			j++
		}
		if tag[i:j] == flag {
			return true
		}
		i = j + 1
	}
	return false
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	b := []byte(s)
	if b[0] >= 'A' && b[0] <= 'Z' {
		b[0] += 'a' - 'A'
	}
	return string(b)
}

func joinKey(path, key string) string {
	switch {
	case path == "":
		return key
	case key == "":
		return path
	default:
		return path + "." + key
	}
}

func mappingShape(t reflect.Type) any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if !reflect.PointerTo(t).Implements(mappingShaperType) {
		return nil
	}
	return reflect.New(t).Interface().(mappingShaper).YAMLMapping()
}

func implementsUnmarshaler(t reflect.Type) bool {
	if t.Implements(yamlUnmarshalerType) {
		return true
	}
	if reflect.PointerTo(t).Implements(yamlUnmarshalerType) {
		return true
	}
	return false
}
