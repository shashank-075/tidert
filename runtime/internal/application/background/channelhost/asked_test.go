package channelhost

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

func TestATurnTheAppAsksForIsRunOnceAndAnswered(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(turn Turn) (string, error) { return "done: " + turn.Text, nil })
	link := cq.Link{Instance: "support", Sender: "lea", UserID: "user-lea"}
	for range 2 {
		if err := w.host.Ask(context.Background(), link, AskedTurn{ID: "routine-1", Text: "list the shows", Context: map[string]any{"source": "routine"}}); err != nil {
			t.Fatal(err)
		}
	}
	if got := w.receive(t); got != "lea: done: list the shows" {
		t.Fatalf("got %q", got)
	}
	w.silent(t)
	w.runtime.mu.Lock()
	defer w.runtime.mu.Unlock()
	if len(w.runtime.turns) != 1 || w.runtime.turns[0].Person.Context["source"] != "routine" {
		t.Fatalf("turns: %+v", w.runtime.turns)
	}
}

func TestATurnTheAppAsksForFailsWithoutAWordToThePerson(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(Turn) (string, error) { return "", errors.New("no") })
	if err := w.host.Ask(context.Background(), cq.Link{Instance: "support", Sender: "lea"}, AskedTurn{ID: "r", Text: "work"}); err != nil {
		t.Fatal(err)
	}
	w.silent(t)
}

func TestATurnTheAppAsksForNeverAnswersForThePerson(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(Turn) (string, error) { return "", nil })
	raw, _ := json.Marshal(openAsk{Ask: Ask{ID: "a", Text: "Send it?"}})
	if err := w.host.Ask(context.Background(), cq.Link{Instance: "support", Sender: "lea", Ask: raw}, AskedTurn{ID: "r", Text: "work"}); !errors.Is(err, ErrAskOpen) {
		t.Fatalf("got %v", err)
	}
}

func TestAPluginCannotGiveATurnOfTheApp(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(Turn) (string, error) { return "", nil })
	ev := said("lea", "work")
	ev.ID, ev.Type = "forged", eventAsked
	if err := w.host.store(context.Background(), "support", []channel.Event{ev}); err == nil {
		t.Fatal("it was stored")
	}
}

func TestTheAnswerOfAnAskedTurnWaitsLikeAMessageOfTheApp(t *testing.T) {
	t.Parallel()
	asked := &askedEvent{placedEvent: placedEvent{Event: channel.Event{ID: "r"}}, Template: &channel.Template{Name: "news"}}
	h := &Host{}
	items := asked.marks(h.messages(cq.Item{ID: 1, Instance: "support", Chat: "lea", Payload: []byte("{}")}, "text",
		channel.Message{Type: channel.MessageText, Text: "one"}, channel.Message{Type: channel.MessageText, Text: "two"}))
	for i, parts := range []int{2, 0} {
		var out outbound
		if err := json.Unmarshal(items[i].Payload, &out); err != nil {
			t.Fatal(err)
		}
		if out.ID != "r" || out.Template == nil || out.Template.Name != "news" || out.Parts != parts {
			t.Errorf("message %d: %+v", i, out)
		}
	}
}

func TestStopWords(t *testing.T) {
	t.Parallel()
	spec := InstanceSpec{StopWords: []string{"stop", "arrête"}}
	for text, want := range map[string]bool{
		"/stop": true, "Stop": true, " STOP! ": true, "Arrête.": true, "": false, "!": false, "stop the invoices": false, "don't stop": false,
	} {
		ev := said("lea", text)
		ev.At = time.Now()
		if spec.isStop(ev) != want {
			t.Errorf("%q: got %v", text, !want)
		}
		if (InstanceSpec{}).isStop(ev) != (text == "/stop") {
			t.Errorf("%q without stop words", text)
		}
	}
}

func TestATurnWhoseContextWithTheLinksWouldNotFitIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(Turn) (string, error) { return "", nil })
	half, _ := json.Marshal(map[string]any{"notes": strings.Repeat("a", 10<<10)})
	link := cq.Link{Instance: "support", Sender: "lea", Context: half}
	err := w.host.Ask(context.Background(), link, AskedTurn{ID: "big", Text: "work", Context: map[string]any{"history": strings.Repeat("b", 10<<10)}})
	if !errors.Is(err, ErrContextTooLarge) {
		t.Fatalf("each fits, both together do not, and the runtime refuses more than 16 KB on every message: %v", err)
	}
	if err := w.host.Ask(context.Background(), link, AskedTurn{ID: "small", Text: "work", Context: map[string]any{"source": "routine"}}); err != nil {
		t.Fatal(err)
	}
}
