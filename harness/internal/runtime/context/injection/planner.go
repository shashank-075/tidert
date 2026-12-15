package injection

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/tokencount"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
)

func sanitizeToolName(name string) string {
	idx := strings.Index(name, ".")
	if idx == -1 {
		return name
	}
	return name[:idx] + "__" + name[idx+1:]
}

const mcpModulePrefix = "mcp_"

func mcpWireAlias(fqn string) (alias, canonical string, ok bool) {
	canonical = toolname.Canonicalize(fqn)
	if !strings.HasPrefix(canonical, mcpModulePrefix) {
		return "", "", false
	}
	dot := strings.IndexByte(canonical, '.')
	if dot < 0 || dot+1 >= len(canonical) {
		return "", "", false
	}
	return canonical[dot+1:], canonical, true
}

func mcpServerOf(canonical string) string {
	s := strings.TrimPrefix(canonical, mcpModulePrefix)
	if dot := strings.IndexByte(s, '.'); dot >= 0 {
		return s[:dot]
	}
	return s
}

func disambiguateMCPAliases(specs []llm.ToolSpec) {
	fixed := make(map[string]bool, len(specs))
	mcpCount := make(map[string]int, len(specs))
	for i := range specs {
		if specs[i].Canonical == "" {
			fixed[specs[i].Name] = true
		} else {
			mcpCount[specs[i].Name]++
		}
	}
	taken := make(map[string]bool, len(specs))
	for name := range fixed {
		taken[name] = true
	}
	for i := range specs {
		if specs[i].Canonical == "" {
			continue
		}
		name := specs[i].Name
		if !fixed[name] && mcpCount[name] == 1 {
			taken[name] = true
			continue
		}
		server := mcpServerOf(specs[i].Canonical)
		cand := name + "_" + server
		for n := 2; taken[cand]; n++ {
			cand = name + "_" + server + "_" + strconv.Itoa(n)
		}
		specs[i].Name = cand
		taken[cand] = true
	}
}

type Planner struct {
	ContextRatio float64
}

func (p *Planner) Plan(
	idx *index.ToolIndex,
	agent *schema.Agent,
	runtime *schema.RuntimeBlock,
) Decision {
	if p == nil {
		p = &Planner{}
	}

	mode, overrideUsed := resolveModeOverride(runtime)
	contextWindow := resolveContextWindow(agent, runtime)
	ratio := p.ContextRatio
	if ratio <= 0 {
		ratio = MaxContextRatio
	}
	budget := int(float64(contextWindow) * ratio)

	model := ""
	if agent != nil {
		model = agent.Brain.Model
	}

	directSchemas := buildDirectSchemas(idx)
	compactSchemas := buildCompactSchemas(idx)
	toolTokens, toolsExact := schemaTokens(directSchemas, model)
	compactTokens, compactExact := schemaTokens(compactSchemas, model)
	total := 0
	if idx != nil {
		total = len(idx.Tools)
	}

	if !overrideUsed {
		mode = autoChooseMode(len(directSchemas), total, toolTokens, toolsExact, compactTokens, compactExact, budget)
	}

	reason := ""
	if overrideUsed && runtime != nil {
		reason = "runtime.tool_injection forced " + string(runtime.ToolInjection)
	}

	canSwitchMode := runtime != nil && runtime.AgentCanSwitchMode && len(runtime.Modes) > 0
	var candidates []Candidate
	if mode == ModeFocused {
		candidates = focusCandidates(idx, model)
	}
	return Decision{
		Mode:           mode,
		Candidates:     candidates,
		Tools:          assembleToolList(mode, directSchemas, idx, canSwitchMode),
		ContextWindow:  contextWindow,
		Budget:         budget,
		ToolTokens:     toolTokens,
		CompactTokens:  compactTokens,
		OverrideUsed:   overrideUsed,
		OverrideReason: reason,
	}
}

// autoChooseMode picks a tool-injection mode from EXACT token counts only — it
// never approximates (no chars/4). The guiding rule: if we cannot count a
// model's tokens exactly, we do NOT fall back to discovery; we default to DIRECT
// (show the tools). Discovery is only chosen when either every tool is
// discovery-only, or an exact count proves the schemas genuinely overflow the
// budget. An app that WANTS discovery sets runtime.tool_injection explicitly,
// which is handled as an override before this function is ever reached.
func autoChooseMode(directCount, totalCount, toolTokens int, toolsExact bool, compactTokens int, compactExact bool, budget int) Mode {
	switch {
	case directCount == 0 && totalCount > 0:
		// No tool can be exposed directly (all discovery-only) — discovery is the
		// only possible mode, independent of counting.
		return ModeDiscovery
	case !toolsExact:
		// No exact tokenizer for this model → we refuse to guess the size. Default
		// to direct rather than forcing discovery (previously this line forced
		// discovery, which is what made non-OpenAI agents flail on tool lookup).
		return ModeDirect
	case toolTokens <= budget:
		return ModeDirect
	case !compactExact:
		// Full schemas are exactly measured as too large, but the compact schemas
		// can't be measured exactly. Same principle: no exact count → don't guess,
		// prefer direct over discovery.
		return ModeDirect
	case compactTokens <= budget:
		return ModeCompactDirect
	default:
		// Exactly measured and genuinely too large even compacted → discovery.
		return ModeDiscovery
	}
}

func hasDynamicCatalog(idx *index.ToolIndex) bool {
	if idx == nil {
		return false
	}
	for _, fqn := range idx.FQNList() {
		if t := idx.Get(fqn); t != nil && t.DiscoveryOnly {
			return true
		}
	}
	return false
}

func buildDirectSchemas(idx *index.ToolIndex) []llm.ToolSpec {
	if idx == nil {
		return nil
	}
	fqns := idx.FQNList()
	out := make([]llm.ToolSpec, 0, len(fqns))
	for _, fqn := range fqns {
		t := idx.Get(fqn)
		if t == nil {
			continue
		}
		if t.DiscoveryOnly {
			continue
		}
		name, canonical := sanitizeToolName(t.FQN), ""
		if alias, canon, ok := mcpWireAlias(t.FQN); ok {
			name, canonical = alias, canon
		}
		out = append(out, llm.ToolSpec{
			Name:        name,
			Description: t.Description,
			Parameters:  paramsToJSONSchema(t.Params),
			Canonical:   canonical,
		})
	}
	return out
}

func focusCandidates(idx *index.ToolIndex, model string) []Candidate {
	specs := buildDirectSchemas(idx)
	fqns := make([]string, 0, len(specs))
	for _, fqn := range idx.FQNList() {
		if t := idx.Get(fqn); t != nil && !t.DiscoveryOnly {
			fqns = append(fqns, fqn)
		}
	}
	reserved := builtinsForMode(ModeFocused, true, false)
	for i := range reserved {
		reserved[i].Name = sanitizeToolName(reserved[i].Name)
	}
	named := append(slices.Clone(reserved), specs...)
	disambiguateMCPAliases(named)
	out := make([]Candidate, 0, len(specs))
	for i, spec := range named[len(reserved):] {
		out = append(out, NewCandidate(spec, fqns[i], idx.Get(fqns[i]).Tags, model))
	}
	return out
}

func buildCompactSchemas(idx *index.ToolIndex) []llm.ToolSpec {
	if idx == nil {
		return nil
	}
	fqns := idx.FQNList()
	out := make([]llm.ToolSpec, 0, len(fqns))
	for _, fqn := range fqns {
		t := idx.Get(fqn)
		if t == nil {
			continue
		}
		desc := t.Description
		if i := indexOf(desc, '.'); i > 0 && i < 120 {
			desc = desc[:i+1]
		}
		name, canonical := sanitizeToolName(t.FQN), ""
		if alias, canon, ok := mcpWireAlias(t.FQN); ok {
			name, canonical = alias, canon
		}
		out = append(out, llm.ToolSpec{
			Name:        name,
			Description: desc,
			Canonical:   canonical,
		})
	}
	return out
}

func assembleToolList(mode Mode, direct []llm.ToolSpec, idx *index.ToolIndex, canSwitchMode bool) []llm.ToolSpec {
	hasTools := idx != nil && len(idx.Tools) > 0
	builtins := builtinsForMode(mode, hasTools, hasDynamicCatalog(idx))
	// change_mode is opt-in (runtime.agent_can_switch_mode) and independent of
	// the tool index, so it rides alongside the mode's builtins in every branch
	// below (each one includes `builtins`). Off by default → nothing added.
	if canSwitchMode {
		builtins = append(builtins, changeModeToolSpec())
	}
	// Knowledge search, reply and attach_file ride along with any agent that has
	// tools; a pure chat agent gets none, so a model without tool calling works.
	if hasTools && mode != ModeFocused {
		builtins = append(builtins, knowledgeSearchToolSpec(), replyToolSpec(), attachFileToolSpec())
	}
	for i := range builtins {
		builtins[i].Name = sanitizeToolName(builtins[i].Name)
	}
	switch mode {
	case ModeDirect:
		out := make([]llm.ToolSpec, 0, len(builtins)+len(direct))
		out = append(out, builtins...)
		out = append(out, direct...)
		disambiguateMCPAliases(out)
		return out
	case ModeCompactDirect:
		compact := buildCompactSchemas(idx)
		out := make([]llm.ToolSpec, 0, len(builtins)+len(compact))
		out = append(out, builtins...)
		out = append(out, compact...)
		disambiguateMCPAliases(out)
		return out
	case ModeDiscovery:
		return builtins
	default:
		return builtins
	}
}

const maxCountedSchemas = 4096

type countedSchema struct {
	schema, model string
}

var (
	countedSchemasMu sync.Mutex
	countedSchemas   = map[countedSchema]int{}
)

func schemaTokenCount(schema, model string) (int, bool) {
	key := countedSchema{schema, model}
	countedSchemasMu.Lock()
	n, known := countedSchemas[key]
	countedSchemasMu.Unlock()
	if known {
		return n, true
	}
	n, ok := tokencount.OfflineExactCount(schema, model)
	if !ok {
		return 0, false
	}
	countedSchemasMu.Lock()
	if len(countedSchemas) >= maxCountedSchemas {
		clear(countedSchemas)
	}
	countedSchemas[key] = n
	countedSchemasMu.Unlock()
	return n, true
}

func schemaTokens(schemas []llm.ToolSpec, model string) (int, bool) {
	total := 0
	for _, t := range schemas {
		b, err := json.Marshal(t)
		if err != nil {
			return 0, false
		}
		n, ok := schemaTokenCount(string(b), model)
		if !ok {
			return 0, false
		}
		total += n
	}
	return total, true
}

func paramsToJSONSchema(params []tool.ParamSpec) map[string]any {
	props := make(map[string]any, len(params))
	required := make([]string, 0, len(params))
	for _, p := range params {
		props[p.Name] = paramToSchema(p)
		if p.Required {
			required = append(required, p.Name)
		}
	}
	return map[string]any{
		"type":       "object",
		"properties": props,
		"required":   required,
	}
}

func AddIntentParam(tools []llm.ToolSpec) {
	for i := range tools {
		params := tools[i].Parameters
		if params == nil {
			continue
		}
		props, _ := params["properties"].(map[string]any)
		if props == nil {
			continue
		}
		if _, exists := props["intent"]; exists {
			continue
		}
		props["intent"] = map[string]any{
			"type": "string",
			"description": "Status label shown to the user, live, while this call runs. " +
				"Name the action as a THING, never as something to do: take the verb you were about to write and put it in its noun form first.\n" +
				"\"Ajouter le bouton\" -> \"Ajout du bouton\"\n" +
				"\"Install the dependencies\" -> \"Installing the dependencies\"\n" +
				"Write it in the user's language. 3-6 words, no final period.",
		}
		if req, ok := params["required"].([]string); ok {
			params["required"] = append([]string{"intent"}, req...)
		} else {
			params["required"] = []string{"intent"}
		}
	}
}

func paramToSchema(p tool.ParamSpec) map[string]any {
	if p.Schema != nil {
		return maps.Clone(p.Schema)
	}
	m := jsonSchemaType(p.Type)
	m["description"] = p.Description
	if p.Default != nil {
		m["default"] = p.Default
	}
	if len(p.Enum) > 0 {
		m["enum"] = p.Enum
	}
	return m
}

func jsonSchemaType(t string) map[string]any {
	switch t {
	case "string_list":
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	case "string_or_string_list":
		return map[string]any{"anyOf": []any{
			map[string]any{"type": "string"},
			map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		}}
	case "int", "integer":
		return map[string]any{"type": "integer"}
	case "float", "number", "double":
		return map[string]any{"type": "number"}
	case "bool", "boolean":
		return map[string]any{"type": "boolean"}
	case "array", "list":
		return map[string]any{"type": "array"}
	case "object", "map", "dict":
		return map[string]any{"type": "object"}
	case "regex", "string", "":
		return map[string]any{"type": "string"}
	default:
		return map[string]any{"type": "string"}
	}
}

func indexOf(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}
