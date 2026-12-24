package commands

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tidert/tidert/clients/cli/internal/client"
)

type scriptedChat struct {
	turns  [][]client.SessionEvent
	seq    uint64
	events []client.SessionEvent
}

func (s *scriptedChat) CreateSession(context.Context, string, client.CreateSessionRequest) (*client.CreateSessionResponse, error) {
	return &client.CreateSessionResponse{SessionID: "s1"}, nil
}

func (s *scriptedChat) PostMessage(_ context.Context, _, _, content, _ string) (*client.PostMessageResponse, error) {
	s.seq++
	sent := s.seq
	turn := s.turns[0]
	s.turns = s.turns[1:]
	for _, ev := range turn {
		s.seq++
		ev.Seq = s.seq
		s.events = append(s.events, ev)
	}
	return &client.PostMessageResponse{Seq: sent}, nil
}

func (s *scriptedChat) Events(_ context.Context, _, _ string, since uint64) ([]client.SessionEvent, error) {
	var out []client.SessionEvent
	for _, ev := range s.events {
		if ev.Seq > since {
			out = append(out, ev)
		}
	}
	return out, nil
}

func answered(text, status string) []client.SessionEvent {
	return []client.SessionEvent{
		{Type: "turn_started"},
		{Type: "assistant_message", Payload: map[string]any{"parts": []any{map[string]any{"type": "text", "text": text}}}},
		{Type: "turn_ended", Payload: map[string]any{"status": status}},
	}
}

func TestChatLines_EachLineIsATurnAndOnlyAnswersReachTheOutput(t *testing.T) {
	c := &scriptedChat{turns: [][]client.SessionEvent{answered("first answer", "done"), answered("second answer", "done")}}
	var out, errOut bytes.Buffer
	err := runChatLines(context.Background(), c, "app", "", "", strings.NewReader("one\n\ntwo\n"), &out, &errOut, 0)
	if err != nil || out.String() != "first answer\nsecond answer\n" {
		t.Fatalf("%v %q", err, out.String())
	}
}

func TestChatLines_AFailedTurnOrAnApprovalStopsWithAnError(t *testing.T) {
	c := &scriptedChat{turns: [][]client.SessionEvent{answered("", "errored")}}
	var out, errOut bytes.Buffer
	if err := runChatLines(context.Background(), c, "app", "", "", strings.NewReader("one\n"), &out, &errOut, 0); !errors.Is(err, errChatTurnFailed) {
		t.Fatalf("got %v", err)
	}
	c = &scriptedChat{turns: [][]client.SessionEvent{{{Type: "turn_started"}, {Type: "approval_request"}}}}
	err := runChatLines(context.Background(), c, "app", "", "", strings.NewReader("one\n"), &out, &errOut, 0)
	if err == nil || !strings.Contains(err.Error(), "--session s1") {
		t.Fatalf("the error says how to answer it: %v", err)
	}
}
