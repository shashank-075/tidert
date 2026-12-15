package injection

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
)

const DefaultFocusBudget = 10000

type Candidate struct {
	Spec llm.ToolSpec
	FQN  string
	Tags []string
	// Size is the schema's tokens. Exact when the model's tokenizer is known (counted offline, no network); only for
	// a model no tokenizer covers is it the schema's characters divided by 4, the last resort.
	Size  int
	Exact bool
	model string
}

// NewCandidate sizes a tool for the focus budget with the tokenizer of the model that will read it.
func NewCandidate(spec llm.ToolSpec, fqn string, tags []string, model string) Candidate {
	c := Candidate{Spec: spec, FQN: fqn, Tags: tags, model: model}
	c.Size, c.Exact = schemaSize(spec, model)
	return c
}

func schemaSize(spec llm.ToolSpec, model string) (int, bool) {
	b, _ := json.Marshal(spec)
	if n, ok := schemaTokenCount(string(b), model); ok {
		return n, true
	}
	return len(b)/4 + 1, false
}

func (c *Candidate) named(name string) bool {
	return name == c.Spec.Name || name == c.Spec.Canonical || name == c.FQN
}

func Focus(all []Candidate, core []string, req FocusRequest, budget int) (specs []llm.ToolSpec, unknown []string) {
	taken := make([]bool, len(all))
	var missing []string
	find := func(name string) []int {
		var tools, group []int
		for i := range all {
			if all[i].named(name) {
				tools = append(tools, i)
			} else if slices.Contains(all[i].Tags, name) {
				group = append(group, i)
			}
		}
		if len(tools) > 0 {
			return tools
		}
		if len(group) == 0 {
			missing = append(missing, name)
		}
		return group
	}
	used := 0
	take := func(i int) bool {
		if taken[i] {
			return false
		}
		taken[i] = true
		used += all[i].Size
		return true
	}
	byName := func(picked []int) []int {
		slices.SortFunc(picked, func(a, b int) int { return strings.Compare(all[a].Spec.Name, all[b].Spec.Name) })
		return picked
	}

	var order, required, preferred []int
	for _, name := range core {
		for _, i := range find(name) {
			if take(i) {
				order = append(order, i)
			}
		}
	}
	for _, name := range req.Required {
		for _, i := range find(name) {
			if take(i) {
				required = append(required, i)
			}
		}
	}
	for _, name := range req.Preferred {
		for _, i := range find(name) {
			if used+all[i].Size <= budget && take(i) {
				preferred = append(preferred, i)
			}
		}
	}
	order = append(order, byName(required)...)
	order = append(order, byName(preferred)...)
	for _, i := range order {
		specs = append(specs, all[i].Spec)
	}
	missing = slices.DeleteFunc(missing, func(name string) bool { return name == "" })
	slices.Sort(missing)
	return specs, slices.Compact(missing)
}

func ParametersOf(t *index.IndexedTool) map[string]any {
	return paramsToJSONSchema(t.Params)
}

func SpecsOf(all []Candidate) []llm.ToolSpec {
	specs := make([]llm.ToolSpec, 0, len(all))
	for i := range all {
		specs = append(specs, all[i].Spec)
	}
	return specs
}

func AddIntentTo(all []Candidate) {
	AddIntentParam(SpecsOf(all))
	for i := range all {
		all[i].Size, all[i].Exact = schemaSize(all[i].Spec, all[i].model)
	}
}
