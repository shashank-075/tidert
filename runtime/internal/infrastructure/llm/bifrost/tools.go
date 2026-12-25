package bifrost

import (
	"encoding/json"
	"sort"
	"strings"

	schemas "github.com/maximhq/bifrost/core/schemas"

	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm/jsonrepair"
	"github.com/tidert/tidert/runtime/pkg/exactjson"
)

func buildBifrostTools(specs []llm.ToolSpec, encoded bool) []schemas.ChatTool {
	if len(specs) == 0 {
		return nil
	}
	out := make([]schemas.ChatTool, 0, len(specs))
	for i := range specs {
		s := &specs[i]
		fn := &schemas.ChatToolFunction{
			Name: s.Name,
		}
		if encoded {
			fn.Parameters = encodedParameters(s.Parameters)
		} else {
			fn.Parameters = convertJSONSchema(s.Parameters)
		}
		if s.Description != "" {
			desc := s.Description
			fn.Description = &desc
		}
		tool := schemas.ChatTool{
			Type:     schemas.ChatToolTypeFunction,
			Function: fn,
		}
		if s.CacheControl != nil {
			tool.CacheControl = toBifrostCacheControl(s.CacheControl)
		}
		out = append(out, tool)
	}
	return out
}

func convertJSONSchema(raw map[string]any) *schemas.ToolFunctionParameters {
	if raw == nil {
		return &schemas.ToolFunctionParameters{
			Type:       "object",
			Properties: schemas.NewOrderedMap(),
		}
	}
	typ, _ := raw["type"].(string)
	if typ == "" {
		typ = "object"
	}
	out := &schemas.ToolFunctionParameters{Type: typ}

	if d, ok := raw["description"].(string); ok && d != "" {
		out.Description = &d
	}

	props := schemas.NewOrderedMap()
	if rawProps, ok := raw["properties"].(map[string]any); ok && len(rawProps) > 0 {
		keys := make([]string, 0, len(rawProps))
		for k := range rawProps {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		props = schemas.NewOrderedMapWithCapacity(len(keys))
		for _, k := range keys {
			props.Set(k, rawProps[k])
		}
	}
	out.Properties = props

	switch r := raw["required"].(type) {
	case []string:
		if len(r) > 0 {
			cp := make([]string, len(r))
			copy(cp, r)
			out.Required = cp
		}
	case []any:
		if len(r) > 0 {
			req := make([]string, 0, len(r))
			for _, v := range r {
				if s, ok := v.(string); ok {
					req = append(req, s)
				}
			}
			if len(req) > 0 {
				out.Required = req
			}
		}
	}

	return out
}

func toolChoiceAuto() *schemas.ChatToolChoice {
	s := string(schemas.ChatToolChoiceTypeAuto)
	return &schemas.ChatToolChoice{ChatToolChoiceStr: &s}
}

func buildAssistantToolCalls(calls []llm.ChatToolCall) []schemas.ChatAssistantMessageToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]schemas.ChatAssistantMessageToolCall, 0, len(calls))
	for i := range calls {
		c := &calls[i]
		fnName := c.Name
		fn := schemas.ChatAssistantMessageToolCallFunction{
			Name:      &fnName,
			Arguments: encodeArgs(c.Arguments),
		}
		typeStr := "function"
		if c.Type != "" {
			typeStr = c.Type
		}
		id := c.ID
		out = append(out, schemas.ChatAssistantMessageToolCall{
			Index:    uint16(i),
			Type:     &typeStr,
			ID:       &id,
			Function: fn,
		})
	}
	return out
}

func encodeArgs(args map[string]any) string {
	if len(args) == 0 {
		return "{}"
	}
	b, err := json.Marshal(args)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func decodeArgs(s string) map[string]any {
	if s == "" || s == "{}" {
		return nil
	}
	if out, err := exactjson.Object([]byte(s)); err == nil {
		return out
	}
	if v, err := exactjson.Value([]byte(s)); err == nil {
		if arr, ok := v.([]any); ok {
			return map[string]any{llm.ArgsArrayKey: arr}
		}
	}
	// Models that double-encode a shell command break the whole arg JSON; a
	// lenient repair rescues it instead of silently dropping every argument.
	if repaired := jsonrepair.Strings(s); repaired != s {
		if rm, err := exactjson.Object([]byte(repaired)); err == nil {
			return rm
		}
	}
	return nil
}

func extractAssistantToolCalls(am *schemas.ChatAssistantMessage) []llm.ChatToolCall {
	if am == nil || len(am.ToolCalls) == 0 {
		return nil
	}
	out := make([]llm.ChatToolCall, 0, len(am.ToolCalls))
	for i := range am.ToolCalls {
		tc := &am.ToolCalls[i]
		call := llm.ChatToolCall{Arguments: decodeArgs(tc.Function.Arguments)}
		if tc.ID != nil {
			call.ID = *tc.ID
		}
		if tc.Type != nil {
			call.Type = *tc.Type
		} else {
			call.Type = "function"
		}
		if tc.Function.Name != nil {
			call.Name = *tc.Function.Name
		}
		out = append(out, call)
	}
	return out
}

func rawDeltaToolCalls(c *schemas.BifrostStreamChunk) []schemas.ChatAssistantMessageToolCall {
	if c == nil || c.BifrostChatResponse == nil {
		return nil
	}
	cr := c.BifrostChatResponse
	if len(cr.Choices) == 0 {
		return nil
	}
	ch := cr.Choices[0]
	if ch.ChatStreamResponseChoice == nil || ch.ChatStreamResponseChoice.Delta == nil {
		return nil
	}
	return ch.ChatStreamResponseChoice.Delta.ToolCalls
}

func toolCallDeltaInfos(c *schemas.BifrostStreamChunk) []llm.ChatToolCallDelta {
	raw := rawDeltaToolCalls(c)
	if len(raw) == 0 {
		return nil
	}
	out := make([]llm.ChatToolCallDelta, 0, len(raw))
	for i := range raw {
		d := &raw[i]
		info := llm.ChatToolCallDelta{
			Index:     int(d.Index),
			ArgsChars: len(d.Function.Arguments),
			Args:      d.Function.Arguments,
		}
		if d.ID != nil {
			info.ID = *d.ID
		}
		if d.Function.Name != nil {
			info.Name = *d.Function.Name
		}
		out = append(out, info)
	}
	return out
}

type toolCallAccumulator struct {
	order []uint16
	byIdx map[uint16]*accToolCall
}

type accToolCall struct {
	id   string
	name string
	typ  string
	args strings.Builder
}

func newToolCallAccumulator() *toolCallAccumulator {
	return &toolCallAccumulator{byIdx: map[uint16]*accToolCall{}}
}

func (a *toolCallAccumulator) add(deltas []schemas.ChatAssistantMessageToolCall) {
	for i := range deltas {
		d := &deltas[i]
		cur, ok := a.byIdx[d.Index]
		if !ok {
			cur = &accToolCall{}
			a.byIdx[d.Index] = cur
			a.order = append(a.order, d.Index)
		}
		if d.ID != nil && *d.ID != "" {
			cur.id = *d.ID
		}
		if d.Type != nil && *d.Type != "" {
			cur.typ = *d.Type
		}
		if d.Function.Name != nil && *d.Function.Name != "" {
			cur.name = *d.Function.Name
		}
		cur.args.WriteString(d.Function.Arguments)
	}
}

func (a *toolCallAccumulator) merged() []llm.ChatToolCall {
	if len(a.order) == 0 {
		return nil
	}
	out := make([]llm.ChatToolCall, 0, len(a.order))
	for _, idx := range a.order {
		c := a.byIdx[idx]
		typ := c.typ
		if typ == "" {
			typ = "function"
		}
		out = append(out, llm.ChatToolCall{
			ID:        c.id,
			Type:      typ,
			Name:      c.name,
			Arguments: decodeArgs(c.args.String()),
		})
	}
	return out
}
