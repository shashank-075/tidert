package meta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tidert/tidert/harness/internal/runtime"
	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

// maxToolRounds stops a tool that never has enough answers.
const maxToolRounds = 10

// answerTheTool asks the user what a tool needs to know, then lets the tool go on, until it is done.
func (m *MetaDispatcher) answerTheTool(ctx context.Context, call runtime.ToolInvocation, out runtime.ToolOutcome) runtime.ToolOutcome {
	if m.AskUser == nil || call.SessionID == "" {
		return out
	}
	for range maxToolRounds {
		asked, ok := toolQuestions(out)
		if !ok {
			return out
		}
		answers := make(map[string]pkgmodule.ToolAnswer, len(asked.Questions))
		for _, q := range asked.Questions {
			answer, stop := m.askForTool(ctx, call, q)
			if stop != nil {
				return *stop
			}
			answers[q.ID] = answer
		}
		next, cancel := runtime.AfterPerson(ctx)
		out = m.Inner.Dispatch(pkgmodule.WithToolInput(next, &pkgmodule.ToolInput{State: asked.State, Answers: answers}), call)
		cancel()
	}
	if _, asks := toolQuestions(out); asks {
		return errored(call.Name + ": the tool keeps asking the user and never finishes")
	}
	return out
}

// toolQuestions reads what a tool asks. A module in a worker sends it as plain JSON.
func toolQuestions(out runtime.ToolOutcome) (pkgmodule.ToolQuestions, bool) {
	v, asks := out.Metadata[pkgmodule.InputRequired]
	if !asks {
		return pkgmodule.ToolQuestions{}, false
	}
	if asked, ok := v.(pkgmodule.ToolQuestions); ok {
		return asked, true
	}
	var asked pkgmodule.ToolQuestions
	raw, err := json.Marshal(v)
	return asked, err == nil && json.Unmarshal(raw, &asked) == nil
}

func (m *MetaDispatcher) askForTool(ctx context.Context, call runtime.ToolInvocation, q pkgmodule.ToolQuestion) (pkgmodule.ToolAnswer, *runtime.ToolOutcome) {
	fields := questionFields(q.Schema)
	req := AskUserRequest{
		SessionID: call.SessionID, AppID: call.AppID, UserID: call.UserID, TurnID: call.AgentRunID,
		Question: q.Message, ResponseType: "answer", Form: formOf(fields),
	}
	// The person is told who asks: the question comes from the server, not from the agent.
	if mod, _ := SplitFQN(call.Name); mod != "" {
		req.Question = strings.TrimPrefix(mod, "mcp_") + ": " + q.Message
	}
	if len(fields) == 0 {
		req.ResponseType, req.Content = "approval", q.URL
	}
	var reply string
	var err error
	runtime.AskPerson(ctx, func(ctx context.Context) { reply, err = m.AskUser.Ask(ctx, req) })

	var settled AskUserOutcome
	if errors.As(err, &settled) {
		switch settled.Status {
		case "approved":
			return pkgmodule.ToolAnswer{Action: pkgmodule.AnswerAccept}, nil
		case "rejected", "skipped":
			return pkgmodule.ToolAnswer{Action: pkgmodule.AnswerDecline}, nil
		}
		stop := errored("The tool did nothing: it waits for an answer to « " + q.Message + " ». " + settled.Message)
		return pkgmodule.ToolAnswer{}, &stop
	}
	if err != nil {
		stop := errored(call.Name + ": " + err.Error())
		return pkgmodule.ToolAnswer{}, &stop
	}
	content, ok := answerContent(fields, coerceAskUserReply(req, reply))
	if !ok {
		stop := errored("The tool did nothing: it asked « " + q.Message + " » and the user answered « " + strings.TrimSpace(reply) + " ». Do what they say; if the tool is still needed, call it again.")
		return pkgmodule.ToolAnswer{}, &stop
	}
	return pkgmodule.ToolAnswer{Action: pkgmodule.AnswerAccept, Content: content}, nil
}

// questionField is one field of a tool's question, as its JSON Schema describes it.
type questionField struct {
	name, kind string
	shown      map[string]any
	// values gives the value the tool expects for each option shown.
	values map[string]any
}

func questionFields(schema map[string]any) []questionField {
	properties, _ := schema["properties"].(map[string]any)
	required := map[string]bool{}
	if names, ok := schema["required"].([]any); ok {
		for _, n := range names {
			required[fmt.Sprint(n)] = true
		}
	}
	fields := make([]questionField, 0, len(properties))
	for name, v := range properties {
		p, _ := v.(map[string]any)
		fields = append(fields, fieldOf(name, p, required[name]))
	}
	slices.SortFunc(fields, func(a, b questionField) int {
		if required[a.name] != required[b.name] {
			if required[a.name] {
				return -1
			}
			return 1
		}
		return strings.Compare(a.name, b.name)
	})
	return fields
}

func fieldOf(name string, p map[string]any, required bool) questionField {
	f := questionField{name: name, shown: map[string]any{"name": name, "label": name, "required": required}}
	if title, _ := p["title"].(string); title != "" {
		f.shown["label"] = title
	}
	for _, k := range []string{"description", "default"} {
		if v, has := p[k]; has {
			f.shown[k] = v
		}
	}
	kind, _ := p["type"].(string)
	choices := p
	if kind == "array" {
		choices, _ = p["items"].(map[string]any)
	}
	options, values := optionsOf(choices)
	switch {
	case kind == "array":
		f.kind = "multiselect"
	case len(options) > 0:
		f.kind = "select"
	case kind == "string":
		format, _ := p["format"].(string)
		switch format {
		case "email", "date":
			f.kind = format
		case "uri":
			f.kind = "url"
		default:
			f.kind = "text"
		}
	default:
		f.kind = canonFieldType(kind)
	}
	f.shown["type"] = f.kind
	if len(options) > 0 {
		f.shown["options"], f.values = options, values
	}
	return f
}

// optionsOf reads the choices of a field: plain values, or values with a title.
func optionsOf(p map[string]any) ([]string, map[string]any) {
	titled, _ := p["oneOf"].([]any)
	if len(titled) == 0 {
		titled, _ = p["anyOf"].([]any)
	}
	plain, _ := p["enum"].([]any)
	names, _ := p["enumNames"].([]any)
	options, values := make([]string, 0, len(titled)+len(plain)), map[string]any{}
	add := func(label string, value any) {
		if label == "" {
			label = fmt.Sprint(value)
		}
		options = append(options, label)
		values[label] = value
	}
	for _, o := range titled {
		c, _ := o.(map[string]any)
		title, _ := c["title"].(string)
		if v, has := c["const"]; has {
			add(title, v)
		}
	}
	for i, v := range plain {
		label := ""
		if i < len(names) {
			label, _ = names[i].(string)
		}
		add(label, v)
	}
	return options, values
}

func formOf(fields []questionField) []map[string]any {
	form := make([]map[string]any, len(fields))
	for i, f := range fields {
		form[i] = f.shown
	}
	return form
}

// answerContent turns the reply into the values the tool expects. A reply in free text, from a channel without forms,
// answers a question that has one field.
func answerContent(fields []questionField, reply string) (map[string]any, bool) {
	var given map[string]any
	if json.Unmarshal([]byte(reply), &given) != nil {
		if len(fields) != 1 || strings.TrimSpace(reply) == "" {
			return nil, false
		}
		one := fields[0].name
		given = map[string]any{}
		_ = json.Unmarshal([]byte(coerceAskUserReply(AskUserRequest{Form: formOf(fields)}, string(mustJSON(map[string]any{one: strings.TrimSpace(reply)})))), &given)
	}
	content := make(map[string]any, len(fields))
	for _, f := range fields {
		v, has := given[f.name]
		if !has || v == nil || v == "" {
			continue
		}
		value, ok := f.value(v)
		if !ok {
			return nil, false
		}
		content[f.name] = value
	}
	return content, true
}

func (f questionField) value(v any) (any, bool) {
	switch f.kind {
	case "multiselect":
		list, isList := v.([]any)
		if !isList {
			for _, s := range strings.Split(fmt.Sprint(v), ",") {
				list = append(list, strings.TrimSpace(s))
			}
		}
		out := make([]any, 0, len(list))
		for _, one := range list {
			picked, ok := f.option(one)
			if !ok {
				return nil, false
			}
			out = append(out, picked)
		}
		return out, true
	case "select":
		return f.option(v)
	case "number", "integer":
		switch v.(type) {
		case float64, int64:
			return v, true
		}
		return nil, false
	}
	return v, true
}

func (f questionField) option(v any) (any, bool) {
	if f.values == nil {
		return v, true
	}
	said := strings.TrimSpace(fmt.Sprint(v))
	for label, value := range f.values {
		if strings.EqualFold(label, said) || strings.EqualFold(fmt.Sprint(value), said) {
			return value, true
		}
	}
	return nil, false
}

func mustJSON(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}
