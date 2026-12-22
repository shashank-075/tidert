package channelhost

import (
	"reflect"
	"testing"
)

func TestWhatATypedAnswerDecides(t *testing.T) {
	t.Parallel()
	texts := Texts{}.withDefaults()
	action, _ := texts.ask(apiAsk{ID: "a", Kind: "tool_call", Action: "pay", Params: map[string]any{"to": "Sam", "amount": 900}})
	if want := texts.ApproveAction + "\n\npay\namount: 900\nto: Sam"; action.Text != want {
		t.Errorf("the action reads %q", action.Text)
	}
	free, _ := texts.ask(apiAsk{ID: "b", Kind: "question", Question: "Which city?"})
	city, _ := texts.ask(apiAsk{ID: "c", Kind: "question", Question: "Which city?", Choices: []string{"Paris", "Lyon"}})
	cities, _ := texts.ask(apiAsk{ID: "d", Kind: "question", Question: "Which ones?", Choices: []string{"Paris", "Lyon", "Nice"}, AllowMultiple: true})
	secret, _ := texts.ask(apiAsk{ID: "e", Kind: "question", ResponseType: "secret", Question: "Your key?"})
	if _, shown := texts.ask(apiAsk{ID: "f", Kind: "mode_switch"}); shown {
		t.Error("a mode switch is not asked in a chat")
	}

	yes, answer := &Decision{Approve: true}, func(s string) *Decision { return &Decision{Approve: true, Answer: s} }
	for _, c := range []struct {
		name string
		open openAsk
		text string
		want *Decision
	}{
		{"the number of an action", openAsk{Ask: action}, " 1 ", yes},
		{"the exact label", openAsk{Ask: action}, "refuse", &Decision{}},
		{"a yes in words approves nothing", openAsk{Ask: action}, "yes go ahead", nil},
		{"a number when there are buttons", openAsk{Ask: action, Buttons: true}, "1", nil},
		{"a number that is not a choice", openAsk{Ask: action}, "3", nil},
		{"any text answers a question", openAsk{Ask: free}, "Nice", answer("Nice")},
		{"a choice by number", openAsk{Ask: city}, "2", answer("Lyon")},
		{"another city than the choices", openAsk{Ask: city, Buttons: true}, "Nice", answer("Nice")},
		{"a number beside buttons is a text", openAsk{Ask: city, Buttons: true}, "2", answer("2")},
		{"several choices", openAsk{Ask: cities}, "1, 3", answer("Paris, Nice")},
		{"a secret is not taken from a chat", openAsk{Ask: secret}, "sk-123", nil},
	} {
		if got := c.open.typed(c.text); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
	open := openAsk{Ask: action, Buttons: true}
	if d := open.pressed(action.buttonID(0)); d == nil || !d.Approve {
		t.Errorf("the first button: %+v", d)
	}
	if d := open.pressed(city.buttonID(0)); d != nil {
		t.Errorf("the button of an older ask decides %+v", d)
	}
	if id := action.buttonID(10); len(id) > 20 {
		t.Errorf("a button id of %d characters is refused by some platforms", len(id))
	}
}
