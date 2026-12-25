package server

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const v1OpenAPITodoFile = "testdata/v1_openapi_todo.txt"
const v1OpenAPINeedsFile = "testdata/v1_openapi_needs.txt"

type v1Sample struct {
	method, path, test string
	status             int
	request, response  []byte
	contentType        string
}

var (
	v1SamplesMu sync.Mutex
	v1Samples   []v1Sample
)

func v1RecordSample(t *testing.T, method, path string, status int, contentType string, request, response []byte) {
	v1SamplesMu.Lock()
	defer v1SamplesMu.Unlock()
	v1Samples = append(v1Samples, v1Sample{method: method, path: path, test: t.Name(), status: status, request: request, response: response, contentType: contentType})
	if out := os.Getenv("TIDERT_V1_SAMPLES"); out != "" {
		line, _ := json.Marshal(map[string]any{"method": method, "path": path, "status": status, "content_type": contentType, "request": string(request), "response": string(response)})
		if f, err := os.OpenFile(out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
	}
}

func TestMain(m *testing.M) {
	code := m.Run()
	if code == 0 {
		problems := v1CheckSamples()
		if f := flag.Lookup("test.run"); f != nil && f.Value.String() == "" {
			problems = append(problems, v1UnprovenOps()...)
		}
		if len(problems) > 0 {
			fmt.Fprintf(os.Stderr, "\n/v1 sent or took what openapi/v1.yaml does not say (CONTRIBUTING.md#never-break-v1):\n  %s\nDescribe each field in openapi/v1.yaml: a client reads only the spec.\n", strings.Join(problems, "\n  "))
			code = 1
		}
	}
	os.Exit(code)
}

type v1SpecOp struct {
	template string
	method   string
	pattern  *regexp.Regexp
	params   int
}

func v1SpecOps() []v1SpecOp {
	var ops []v1SpecOp
	for path, methods := range v1OpenAPIPaths() {
		re := "^" + regexp.MustCompile(`\\\{[^}]+\\\}`).ReplaceAllString(regexp.QuoteMeta(path), `[^/]+`) + "$"
		for method := range methods {
			ops = append(ops, v1SpecOp{template: path, method: method, pattern: regexp.MustCompile(re), params: strings.Count(path, "{")})
		}
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].params < ops[j].params })
	return ops
}

func v1FindOp(ops []v1SpecOp, method, path string) *v1SpecOp {
	path, _, _ = strings.Cut(path, "?")
	for i := range ops {
		if ops[i].method == strings.ToLower(method) && ops[i].pattern.MatchString(path) {
			return &ops[i]
		}
	}
	return nil
}

func v1Pointer(parts ...string) string {
	for i, p := range parts {
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(p, "~", "~0"), "/", "~1")
	}
	return "spec.json#/" + strings.Join(parts, "/")
}

func v1Strict(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x)+1)
		for k, sub := range x {
			out[k] = v1Strict(sub)
		}
		if _, ok := x["properties"]; ok {
			if _, set := x["additionalProperties"]; !set {
				out["additionalProperties"] = false
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, sub := range x {
			out[i] = v1Strict(sub)
		}
		return out
	}
	return v
}

func v1StrictSpec() (*jsonschema.Compiler, map[string]any, error) {
	raw, err := json.Marshal(v1Spec())
	if err != nil {
		return nil, nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	doc = v1Strict(doc)
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	if err := c.AddResource("spec.json", doc); err != nil {
		return nil, nil, err
	}
	return c, doc.(map[string]any), nil
}

func v1Dig(doc map[string]any, parts ...string) (map[string]any, bool) {
	cur := doc
	for _, p := range parts {
		next, ok := cur[p].(map[string]any)
		if !ok {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func v1CheckSamples() []string {
	v1SamplesMu.Lock()
	samples := append([]v1Sample(nil), v1Samples...)
	v1SamplesMu.Unlock()
	if len(samples) == 0 {
		return nil
	}
	c, doc, err := v1StrictSpec()
	if err != nil {
		return []string{"openapi/v1.yaml does not compile: " + err.Error()}
	}
	ops := v1SpecOps()
	compiled := map[string]*jsonschema.Schema{}
	validate := func(ptr string, body []byte) error {
		s, ok := compiled[ptr]
		if !ok {
			var err error
			if s, err = c.Compile(ptr); err != nil {
				return fmt.Errorf("the schema does not compile: %w", err)
			}
			compiled[ptr] = s
		}
		v, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
		if err != nil {
			return nil
		}
		return s.Validate(v)
	}
	declared, common, relays := v1SpecErrorCodes(), v1SpecCommonErrors(), v1SpecRelays()
	seen := map[string]bool{}
	var problems []string
	report := func(key, msg string) {
		if !seen[key] {
			seen[key] = true
			problems = append(problems, msg)
		}
	}
	for _, s := range samples {
		if strings.HasPrefix(s.path, "/v1/") && strings.Contains(s.contentType, "text/event-stream") {
			for _, frame := range strings.Split(string(s.response), "\n\n") {
				kind, data := "", ""
				for _, line := range strings.Split(frame, "\n") {
					if v, ok := strings.CutPrefix(line, "event: "); ok {
						kind = v
					} else if v, ok := strings.CutPrefix(line, "data: "); ok {
						data = v
					}
				}
				if kind == "" {
					continue
				}
				if _, ok := v1Dig(doc, "components", "x-events", kind); !ok {
					report("event "+kind, fmt.Sprintf("%s %s sent the event %s in %s, which components.x-events does not describe", s.method, s.path, kind, s.test))
					continue
				}
				if err := validate(v1Pointer("components", "x-events", kind), []byte(data)); err != nil {
					report("event "+kind+" "+oneLine(err), fmt.Sprintf("the event %s sent by %s %s in %s does not fit its schema: %s\n    data: %s", kind, s.method, s.path, s.test, oneLine(err), clip([]byte(data))))
				}
			}
			continue
		}
		if !strings.HasPrefix(s.path, "/v1/") || !strings.Contains(s.contentType, "application/json") {
			continue
		}
		op := v1FindOp(ops, s.method, s.path)
		if op == nil {
			continue
		}
		name := strings.ToUpper(op.method) + " " + op.template
		status := strconv.Itoa(s.status)
		if _, ok := v1Dig(doc, "paths", op.template, op.method, "responses", status, "content", "application/json", "schema"); !ok {
			if s.status < 400 {
				continue
			}
			status = "default"
			if _, ok := v1Dig(doc, "paths", op.template, op.method, "responses", status, "content", "application/json", "schema"); !ok {
				continue
			}
		}
		if err := validate(v1Pointer("paths", op.template, op.method, "responses", status, "content", "application/json", "schema"), s.response); err != nil {
			report(name+" "+status, fmt.Sprintf("%s answered %d in %s, and the body does not fit its schema: %s\n    body: %s", name, s.status, s.test, oneLine(err), clip(s.response)))
		}
		if s.status >= 400 {
			var e struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			key := v1RouteKey(name)
			if json.Unmarshal(s.response, &e) == nil && e.Error.Code != "" && !relays[key] && !declared[key][strconv.Itoa(s.status)][e.Error.Code] && !common[strconv.Itoa(s.status)][e.Error.Code] {
				report(name+" "+strconv.Itoa(s.status)+" "+e.Error.Code, fmt.Sprintf("%s answered %d %s in %s, a code its description does not name for this status", name, s.status, e.Error.Code, s.test))
			}
		}
		if s.status >= 300 || len(bytes.TrimSpace(s.request)) == 0 {
			continue
		}
		if _, ok := v1Dig(doc, "paths", op.template, op.method, "requestBody", "content", "application/json", "schema"); !ok {
			continue
		}
		if err := validate(v1Pointer("paths", op.template, op.method, "requestBody", "content", "application/json", "schema"), s.request); err != nil {
			report(name+" request", fmt.Sprintf("%s took a body its schema refuses in %s: %s\n    body: %s", name, s.test, oneLine(err), clip(s.request)))
		}
	}
	sort.Strings(problems)
	return problems
}

func oneLine(err error) string {
	return strings.Join(strings.Fields(err.Error()), " ")
}

func clip(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 400 {
		return s[:400] + "..."
	}
	return s
}

func v1UndocumentedOps() []string {
	var out []string
	for path, methods := range v1OpenAPIPaths() {
		for method, raw := range methods {
			op, _ := raw.(map[string]any)
			responses, _ := op["responses"].(map[string]any)
			described := false
			for status, r := range responses {
				resp, _ := r.(map[string]any)
				if !strings.HasPrefix(status, "2") {
					continue
				}
				content, _ := resp["content"].(map[string]any)
				if len(content) > 0 || status == "204" {
					described = true
				}
			}
			if !described {
				out = append(out, strings.ToUpper(method)+" "+path)
			}
		}
	}
	sort.Strings(out)
	return out
}

func TestV1OpenAPI_EveryRouteSaysWhatItAnswers(t *testing.T) {
	raw, _ := os.ReadFile(v1OpenAPITodoFile)
	todo := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line != "" {
			todo[line] = true
		}
	}
	undocumented := v1UndocumentedOps()
	var missing []string
	for _, op := range undocumented {
		if !todo[op] {
			missing = append(missing, op)
		}
		delete(todo, op)
	}
	if len(missing) > 0 {
		t.Errorf("these /v1 routes do not say what they answer in openapi/v1.yaml:\n  %s\nDescribe the response a client gets: a client reads only the spec.", strings.Join(missing, "\n  "))
	}
	var done []string
	for op := range todo {
		done = append(done, op)
	}
	sort.Strings(done)
	if len(done) > 0 {
		t.Errorf("these routes are described now: remove them from %s so they stay described:\n  %s", v1OpenAPITodoFile, strings.Join(done, "\n  "))
	}
}

func TestV1OpenAPI_TheSpecCompiles(t *testing.T) {
	c, _, err := v1StrictSpec()
	if err != nil {
		t.Fatal(err)
	}
	for path, methods := range v1OpenAPIPaths() {
		for method, raw := range methods {
			op, _ := raw.(map[string]any)
			responses, _ := op["responses"].(map[string]any)
			for status, r := range responses {
				resp, _ := r.(map[string]any)
				if content, ok := resp["content"].(map[string]any); ok {
					if _, ok := content["application/json"]; ok {
						if _, err := c.Compile(v1Pointer("paths", path, method, "responses", status, "content", "application/json", "schema")); err != nil {
							t.Errorf("%s %s %s: %v", method, path, status, err)
						}
					}
				}
			}
			body, _ := op["requestBody"].(map[string]any)
			if content, _ := body["content"].(map[string]any); content["application/json"] != nil {
				if _, err := c.Compile(v1Pointer("paths", path, method, "requestBody", "content", "application/json", "schema")); err != nil {
					t.Errorf("%s %s request: %v", method, path, err)
				}
			}
		}
	}
}

func v1UnprovenOps() []string {
	raw, _ := os.ReadFile(v1OpenAPITodoFile)
	todo := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		todo[line] = true
	}
	needs, _ := os.ReadFile(v1OpenAPINeedsFile)
	for _, line := range strings.Split(string(needs), "\n") {
		f := strings.Fields(line)
		if len(f) == 3 && !v1HostHas(f[2]) {
			todo[f[0]+" "+f[1]] = true
		}
	}
	ops := v1SpecOps()
	proven := map[string]bool{}
	v1SamplesMu.Lock()
	for _, s := range v1Samples {
		if op := v1FindOp(ops, s.method, s.path); op != nil && s.status < 300 {
			proven[strings.ToUpper(op.method)+" "+op.template] = true
		}
	}
	v1SamplesMu.Unlock()
	var out []string
	for _, op := range ops {
		name := strings.ToUpper(op.method) + " " + op.template
		if !todo[name] && !proven[name] {
			out = append(out, name+" is described, but no test reads a successful answer from it: add one, so the description is proven")
		}
	}
	sort.Strings(out)
	return out
}

func v1HostHas(tool string) bool {
	if _, err := exec.LookPath(tool); err == nil {
		return true
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(home, "."+tool, "bin", tool))
	return err == nil
}
