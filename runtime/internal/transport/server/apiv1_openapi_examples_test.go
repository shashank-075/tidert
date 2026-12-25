package server

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestV1OpenAPI_EveryExampleFitsItsSchema(t *testing.T) {
	c, doc, err := v1StrictSpec()
	if err != nil {
		t.Fatal(err)
	}
	var problems []string
	count := 0
	check := func(where string, ptr string, example any) {
		count++
		s, err := c.Compile(ptr)
		if err != nil {
			problems = append(problems, where+": the schema does not compile: "+err.Error())
			return
		}
		raw, _ := json.Marshal(example)
		v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			problems = append(problems, where+": "+err.Error())
			return
		}
		if err := s.Validate(v); err != nil {
			problems = append(problems, where+": "+oneLine(err))
		}
	}
	paths, _ := doc["paths"].(map[string]any)
	for path, rawItem := range paths {
		item, _ := rawItem.(map[string]any)
		for method, rawOp := range item {
			op, ok := rawOp.(map[string]any)
			if !ok {
				continue
			}
			name := strings.ToUpper(method) + " " + path
			if media, ok := v1Dig(op, "requestBody", "content", "application/json"); ok {
				if ex, ok := media["example"]; ok {
					check(name+" request example", v1Pointer("paths", path, method, "requestBody", "content", "application/json", "schema"), ex)
				}
			}
			responses, _ := op["responses"].(map[string]any)
			for status := range responses {
				media, ok := v1Dig(responses, status, "content", "application/json")
				if !ok {
					continue
				}
				if ex, ok := media["example"]; ok {
					check(name+" "+status+" example", v1Pointer("paths", path, method, "responses", status, "content", "application/json", "schema"), ex)
				}
			}
		}
	}
	if count < 50 {
		t.Fatalf("only %d examples in the description", count)
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatalf("examples that do not fit their schema:\n%s", strings.Join(problems, "\n"))
	}
}
