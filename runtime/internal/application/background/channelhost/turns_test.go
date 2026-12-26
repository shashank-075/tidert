package channelhost

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

func TestTheAppReplacesWhatTheAgentReads(t *testing.T) {
	t.Parallel()
	words := channel.Part{Type: channel.PartText, Text: "typed"}
	voice := channel.Part{Type: channel.PartAudio, Ref: "voice"}
	rider := channel.Part{Type: channel.PartFile, Ref: "rider", Text: "caption"}
	said := channel.Part{Type: channel.PartText, Text: "said"}
	for name, c := range map[string]struct {
		person   Person
		in, want []channel.Part
	}{
		"nothing replaced":                  {Person{}, []channel.Part{words, voice, rider}, []channel.Part{words, voice, rider}},
		"a voice note already transcribed":  {Person{Text: "said"}, []channel.Part{voice}, []channel.Part{said}},
		"a new text for a file":             {Person{Text: "said"}, []channel.Part{rider}, []channel.Part{said, {Type: channel.PartFile, Ref: "rider"}}},
		"a file kept away":                  {Person{NoFiles: true}, []channel.Part{rider}, []channel.Part{{Type: channel.PartText, Text: "caption"}}},
		"a file kept away, with a new text": {Person{NoFiles: true, Text: "said"}, []channel.Part{words, rider}, []channel.Part{said}},
		"files kept away, voice is not one": {Person{NoFiles: true}, []channel.Part{voice, {Type: channel.PartImage, Ref: "photo"}}, []channel.Part{voice}},
	} {
		if got := c.person.reads(channel.Event{Parts: c.in}).Parts; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
	}
}

func TestOnlyTheLastTextOfATurnIsSentWhenAsked(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed",
			"replies":    []map[string]string{{"content": "Let me look."}, {"content": "At 19:45."}},
			"tool_calls": []map[string]any{{"name": "office.get_show", "server": "office", "tool": "get_show", "status": "completed", "input": map[string]any{"id": "7"}, "duration_ms": 12}}})
	}))
	defer srv.Close()
	a := NewAPI(srv.URL, func(string) string { return "key" })
	turn := Turn{Instance: "one", MessageID: "m", Text: "doors?", Person: Person{UserID: "u", Conversation: "c"}}
	if got, err := a.Run(context.Background(), turn); err != nil || got.Text != "Let me look.\n\nAt 19:45." {
		t.Fatalf("got %q, %v", got.Text, err)
	}
	turn.LastOnly = true
	got, err := a.Run(context.Background(), turn)
	if err != nil || got.Text != "At 19:45." {
		t.Fatalf("got %q, %v", got.Text, err)
	}
	if len(got.Tools) != 1 || got.Tools[0].Tool != "get_show" || got.Tools[0].Input["id"] != "7" || got.Tools[0].DurationMs != 12 {
		t.Errorf("the calls of the turn: %+v", got.Tools)
	}
}

func TestATurnThatAToolEndedHasNoLastText(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "ended_by_tool": true, "replies": []map[string]string{{"content": "Let me look."}}})
	}))
	defer srv.Close()
	a := NewAPI(srv.URL, func(string) string { return "key" })
	turn := Turn{Instance: "one", MessageID: "m", Text: "anything new?", Person: Person{UserID: "u", Conversation: "c"}}
	if got, err := a.Run(context.Background(), turn); err != nil || got.Text != "Let me look." {
		t.Fatalf("with all the texts: %q, %v", got.Text, err)
	}
	turn.LastOnly = true
	if got, err := a.Run(context.Background(), turn); err != nil || got.Text != "" {
		t.Fatalf("with the last one only: %q, %v", got.Text, err)
	}
}

func TestTheTurnEventsAreSentOnlyWhenAskedFor(t *testing.T) {
	t.Parallel()
	all := EventSink{URL: "https://example.com"}
	turns := EventSink{URL: "https://example.com", Types: []string{"turn.completed"}}
	for kind, want := range map[eventKind][2]bool{
		eventReceived: {true, false}, eventSent: {true, false}, eventLinked: {true, false}, eventTurnDone: {false, true}, eventTurnFailed: {false, false},
	} {
		if all.wants(kind) != want[0] || turns.wants(kind) != want[1] || (EventSink{}).wants(kind) {
			t.Errorf("%s: %v without types, %v with turn.completed alone", kind, all.wants(kind), turns.wants(kind))
		}
	}
}
