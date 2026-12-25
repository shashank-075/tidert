package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/pkg/harness"
	"github.com/tidert/tidert/runtime/pkg/module"
)

// screenBus stands for the engine, whose rules every call passes, and for the bus behind it.
type screenBus struct {
	gated, direct []harness.ToolInvocation
	fromScreen    bool
	out           harness.ToolOutcome
}

func (b *screenBus) Run(context.Context, harness.TurnInput) (*harness.TurnResult, error) {
	return nil, nil
}

func (b *screenBus) ExecuteToolGated(ctx context.Context, inv harness.ToolInvocation) harness.ToolOutcome {
	b.gated, b.fromScreen = append(b.gated, inv), module.IsScreenCall(ctx)
	return b.out
}

func (b *screenBus) Dispatch(ctx context.Context, inv harness.ToolInvocation) harness.ToolOutcome {
	b.direct, b.fromScreen = append(b.direct, inv), module.IsScreenCall(ctx)
	return b.out
}

func TestV1Screens_AScreenReachesItsOwnServerUnderTheRulesOfTheAgent(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore, x.d.sessionPaths = bus, paths
	eng := &screenBus{out: harness.ToolOutcome{Status: "completed", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: `{"content":[]}`}}}}
	x.d.engine, x.d.toolBus = eng, eng

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["desk"]`)
	auth := func(user string) map[string]string {
		rec, minted := x.do(t, "POST", "/v1/users/"+user+"/token", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("mint: %d %v", rec.Code, minted)
		}
		return map[string]string{"Authorization": "Bearer " + minted["token"].(string)}
	}
	ada, eve := auth("ada"), auth("eve")
	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "ada")
	owner := embedUserPrefix + u.ID

	const sid = "conv-screens"
	add := func(ev sessionstore.Event) {
		ev.SessionID, ev.AppID, ev.UserID = sid, "desk", owner
		if _, err := bus.AppendDurable(t.Context(), ev); err != nil {
			t.Fatal(err)
		}
	}
	add(sessionstore.Event{Type: sessionstore.EventSessionStarted, Meta: &sessionstore.MetaPayload{}})
	for id, meta := range map[string]map[string]any{
		"c1": {module.ScreenKey: map[string]any{"uri": "ui://shop/board.html", "result": map[string]any{"content": []any{}}}},
		"c2": nil,
	} {
		add(sessionstore.Event{Type: sessionstore.EventToolResult, Tool: &sessionstore.ToolPayload{CallID: id, Name: "mcp_shop__board", Status: "completed", Metadata: meta}})
	}

	ask := func(as map[string]string, call, body string) (int, map[string]any) {
		rec, out := x.do(t, "POST", "/v1/conversations/"+sid+"/screens/"+call, as, body)
		return rec.Code, out
	}
	page := `{"method":"resources/read","params":{"uri":"ui://shop/board.html"}}`

	code, out := ask(ada, "c1", page)
	if result, _ := out["result"].(map[string]any); code != http.StatusOK || result["content"] == nil {
		t.Fatalf("the screen: %d %v", code, out)
	}
	if len(eng.direct) != 1 || len(eng.gated) != 0 || !eng.fromScreen || eng.direct[0].Name != "mcp_shop.read_resource" || eng.direct[0].UserID != owner {
		t.Fatalf("direct %+v gated %+v", eng.direct, eng.gated)
	}

	code, out = ask(ada, "c1", `{"method":"tools/call","params":{"name":"next_page","arguments":{"page":2}}}`)
	if code != http.StatusOK || len(eng.gated) != 1 || !eng.fromScreen || eng.gated[0].Name != "mcp_shop.next_page" || eng.gated[0].Args["page"] != float64(2) {
		t.Fatalf("a button: %d %v %+v", code, out, eng.gated)
	}
	if code, _ = ask(ada, "c1", `{"method":"resources/read","params":{"uri":"file:///orders.csv"}}`); code != http.StatusOK || len(eng.gated) != 2 || len(eng.direct) != 1 {
		t.Fatalf("another resource went around the rules: %d %+v", code, eng.direct)
	}

	reached := len(eng.gated) + len(eng.direct)
	for _, c := range []struct {
		as         map[string]string
		call, body string
		status     int
		errCode    string
	}{
		{ada, "c2", page, http.StatusNotFound, "screen_not_found"},
		{ada, "nope", page, http.StatusNotFound, "screen_not_found"},
		{eve, "c1", page, http.StatusNotFound, "conversation_not_found"},
		{ada, "c1", `{"method":"tools/list","params":{}}`, http.StatusUnprocessableEntity, "invalid_request"},
	} {
		if code, out := ask(c.as, c.call, c.body); code != c.status || errCodeOf(out) != c.errCode {
			t.Errorf("%s %s: %d %v", c.call, c.body, code, out)
		}
	}
	if len(eng.gated)+len(eng.direct) != reached {
		t.Fatalf("a refused request reached the server: %+v %+v", eng.gated, eng.direct)
	}

	eng.out = harness.ToolOutcome{Status: "errored", Error: "refused by the user"}
	if code, out = ask(ada, "c1", `{"method":"tools/call","params":{"name":"refund"}}`); code != http.StatusUnprocessableEntity || errCodeOf(out) != "tool_failed" {
		t.Fatalf("a refused call: %d %v", code, out)
	}
}

func TestV1Screens_AReloadedConversationStillHasItsScreens(t *testing.T) {
	ev := sessionstore.Event{Type: sessionstore.EventToolResult, SessionID: "s1", Tool: &sessionstore.ToolPayload{
		CallID: "c1", Name: "mcp_shop__board", Status: "completed", Metadata: map[string]any{module.ScreenKey: map[string]any{"uri": "ui://shop/board.html"}},
	}}
	s := sessionstore.NewSessionState("s1")
	sessionstore.Apply(s, &ev)
	if screen, _ := v1ToolPartOf(s.ToolCalls["c1"], "", false)["screen"].(map[string]any); screen["uri"] != "ui://shop/board.html" {
		t.Fatalf("the screen is lost: %v", screen)
	}
}
