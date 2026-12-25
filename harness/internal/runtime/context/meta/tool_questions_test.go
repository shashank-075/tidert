package meta

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

type askingTool struct {
	schema string
	got    []*pkgmodule.ToolInput
}

func (a *askingTool) Dispatch(ctx context.Context, _ runtime.ToolInvocation) runtime.ToolOutcome {
	in := pkgmodule.ToolInputFrom(ctx)
	a.got = append(a.got, in)
	if in != nil {
		return runtime.ToolOutcome{Status: "completed"}
	}
	var asked any // as a worker sends it
	_ = json.Unmarshal([]byte(`{"state":"s1","questions":[{"id":"q","message":"Which size?","schema":`+a.schema+`}]}`), &asked)
	return runtime.ToolOutcome{Status: "errored", Error: "needs an answer", Metadata: map[string]any{pkgmodule.InputRequired: asked}}
}

type replies struct {
	reply string
	err   error
	asked AskUserRequest
}

func (r *replies) Ask(_ context.Context, req AskUserRequest) (string, error) {
	r.asked = req
	return r.reply, r.err
}

const sizeForm = `{"type":"object","required":["size"],"properties":{
	"count":{"type":"integer"},
	"size":{"type":"string","title":"Size","oneOf":[{"const":"s","title":"Small"},{"const":"l","title":"Large"}]},
	"extras":{"type":"array","items":{"enum":["bag","card"]}}}}`

func askThrough(schema string, person *replies) (*askingTool, runtime.ToolOutcome) {
	tool := &askingTool{schema: schema}
	m := &MetaDispatcher{Inner: tool, AskUser: person}
	return tool, m.Dispatch(context.Background(), runtime.ToolInvocation{Name: "mcp_shop.order", SessionID: "s", CallID: "c"})
}

func TestToolQuestions_TheAnswerReachesTheToolInItsOwnValues(t *testing.T) {
	person := &replies{reply: `{"size":"Large","count":"2","extras":["bag"]}`}
	tool, out := askThrough(sizeForm, person)
	if out.Status != "completed" || len(tool.got) != 2 {
		t.Fatalf("%+v after %d calls", out, len(tool.got))
	}
	want := &pkgmodule.ToolInput{State: "s1", Answers: map[string]pkgmodule.ToolAnswer{
		"q": {Action: "accept", Content: map[string]any{"size": "l", "count": float64(2), "extras": []any{"bag"}}},
	}}
	if !reflect.DeepEqual(tool.got[1], want) {
		t.Fatalf("the tool received %+v, want %+v", tool.got[1], want)
	}
	if person.asked.Question != "shop: Which size?" || len(person.asked.Form) != 3 || person.asked.Form[0]["name"] != "size" ||
		!reflect.DeepEqual(person.asked.Form[0]["options"], []string{"Small", "Large"}) {
		t.Fatalf("the user was asked %+v", person.asked)
	}
}

func TestToolQuestions_FreeTextAnswersAQuestionWithOneField(t *testing.T) {
	tool, out := askThrough(`{"properties":{"size":{"type":"string","enum":["s","l"]}}}`, &replies{reply: "L"})
	if out.Status != "completed" || tool.got[1].Answers["q"].Content["size"] != "l" {
		t.Fatalf("%+v %+v", out, tool.got)
	}
	tool, out = askThrough(sizeForm, &replies{reply: "forget it, call me"})
	if len(tool.got) != 1 || !strings.Contains(out.Error, "forget it, call me") {
		t.Fatalf("the agent must read what the user said: %+v", out)
	}
}

func TestToolQuestions_YesNoAndNoAnswer(t *testing.T) {
	for status, action := range map[string]string{"approved": "accept", "rejected": "decline", "skipped": "decline"} {
		tool, _ := askThrough(`{}`, &replies{err: AskUserOutcome{Status: status}})
		if len(tool.got) != 2 || tool.got[1].Answers["q"].Action != action {
			t.Errorf("%s: the tool received %+v", status, tool.got)
		}
	}
	tool, out := askThrough(`{}`, &replies{err: AskUserOutcome{Status: "pending", Message: "Stop here."}})
	if len(tool.got) != 1 || !strings.Contains(out.Error, "Stop here.") {
		t.Fatalf("a question without an answer ran the tool: %+v", out)
	}
}

func TestToolQuestions_NobodyToAsk(t *testing.T) {
	tool := &askingTool{schema: `{}`}
	out := (&MetaDispatcher{Inner: tool}).Dispatch(context.Background(), runtime.ToolInvocation{Name: "mcp_shop.order", SessionID: "s"})
	if len(tool.got) != 1 || out.Status != "errored" {
		t.Fatalf("%+v", out)
	}
}
