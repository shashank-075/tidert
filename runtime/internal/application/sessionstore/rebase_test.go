package sessionstore

import "testing"

func msgsAfter(s *SessionState, cutoff uint64) []string {
	var out []string
	for _, m := range s.Messages {
		if m.Seq > cutoff {
			out = append(out, m.Role+":"+m.Content)
		}
	}
	return out
}

func TestRebase_AConversationTakesUpTheOriginalAtAMessageWithTheSameContext(t *testing.T) {
	user := func(seq uint64, text string) Event {
		return Event{Seq: seq, Type: EventUserMessage, SessionID: "orig", Message: &MessagePayload{Role: "user", Content: text}}
	}
	answer := func(seq uint64, text string) Event {
		return Event{Seq: seq, Type: EventAssistantMessage, SessionID: "orig", Message: &MessagePayload{Role: "assistant", Content: text}}
	}
	original := []Event{
		{Seq: 1, Type: EventSessionStarted, SessionID: "orig", Meta: &MetaPayload{Title: "Pieces", Workdir: "/data/orig"}},
		user(2, "Find the Blitz deal"),
		answer(3, "Deal 42."),
		{Seq: 4, Type: EventModelChanged, SessionID: "orig"},
		{Seq: 5, Type: EventUserMessage, SessionID: "orig", Message: &MessagePayload{Role: "user", Parts: []MessagePart{{Type: "text", Text: "Draft the mail"}}}},
		{Seq: 6, Type: EventUserMessage, SessionID: "orig::agent::w1", Message: &MessagePayload{Role: "user", Content: "a sub-agent's task"}},
		answer(7, "Drafted."),
		{Seq: 8, Type: EventContextCompacted, SessionID: "orig", CtxCompact: &ContextCompactPayload{CutoffSeq: 3, Summary: "The Blitz deal is 42.", PinnedSeqs: []uint64{2}}},
		{Seq: 9, Type: EventContextSegmentSummarized, SessionID: "orig", CtxSummary: &ContextSummaryPayload{FromSeq: 2, CoversSeq: 5, Summary: "Deal and mail."}},
		{Seq: 10, Type: EventMessageTokens, SessionID: "orig", MsgTokens: &MessageTokensPayload{Seq: 7}},
		user(11, "   "),
		user(12, "Now Club Space"),
		answer(13, "Done."),
	}

	history, err := HistoryBefore(original, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range history {
		if ev.Type == EventSessionStarted || ev.Type == EventModelChanged || ev.SessionID != "orig" || ev.Seq >= 12 {
			t.Fatalf("the history keeps only the root's events before message 3, without its start or model: %+v", ev)
		}
	}
	if _, err := HistoryBefore(original, 4); err != ErrTooFewMessages {
		t.Fatalf("a message past the last: %v", err)
	}

	want := NewSessionState("orig")
	for i := range original[:11] {
		if original[i].SessionID == "orig" {
			Apply(want, &original[i])
		}
	}
	got := NewSessionState("rep")
	Apply(got, &Event{Seq: 1, Type: EventSessionStarted, SessionID: "rep", Meta: &MetaPayload{Title: "Replay", Workdir: "/data/rep"}})
	Apply(got, &Event{Seq: 2, Type: EventModelChanged, SessionID: "rep"})
	rebased := Rebase(history, "rep", "assistant", "u-2", 3)
	for i := range rebased {
		if rebased[i].Seq != uint64(3+i) || rebased[i].SessionID != "rep" || rebased[i].UserID != "u-2" || rebased[i].AppID != "assistant" {
			t.Fatalf("event %d: %+v", i, rebased[i])
		}
		Apply(got, &rebased[i])
	}

	if got.Title != "Replay" || got.Workdir != "/data/rep" {
		t.Fatalf("the conversation keeps its own title and workdir: %q %q", got.Title, got.Workdir)
	}
	if got.ContextCompaction == nil || got.ContextCompaction.Summary != want.ContextCompaction.Summary {
		t.Fatalf("the compaction: %+v", got.ContextCompaction)
	}
	wantAfter, gotAfter := msgsAfter(want, want.ContextCompaction.CutoffSeq), msgsAfter(got, got.ContextCompaction.CutoffSeq)
	if len(gotAfter) == 0 || len(gotAfter) != len(wantAfter) {
		t.Fatalf("the messages past the compaction cutoff: got %v, want %v", gotAfter, wantAfter)
	}
	for i := range wantAfter {
		if gotAfter[i] != wantAfter[i] {
			t.Fatalf("the messages past the compaction cutoff: got %v, want %v", gotAfter, wantAfter)
		}
	}
	pinned := map[uint64]string{}
	for _, m := range got.Messages {
		pinned[m.Seq] = m.Content
	}
	if len(got.ContextCompaction.PinnedSeqs) != 1 || pinned[got.ContextCompaction.PinnedSeqs[0]] != "Find the Blitz deal" {
		t.Fatalf("a pinned message stays pinned: %v", got.ContextCompaction.PinnedSeqs)
	}
	if len(got.SummarySegments) != 1 || len(want.SummarySegments) != 1 {
		t.Fatalf("the summary segments: %+v", got.SummarySegments)
	}
	covered := func(s *SessionState) []string {
		var out []string
		for _, m := range s.Messages {
			if m.Seq >= s.SummarySegments[0].FromSeq && m.Seq <= s.SummarySegments[0].ToSeq {
				out = append(out, m.Content)
			}
		}
		return out
	}
	if a, b := covered(want), covered(got); len(a) != len(b) || a[0] != b[0] || a[len(a)-1] != b[len(b)-1] {
		t.Fatalf("a summary covers the same messages: got %v, want %v", b, a)
	}
	if mt := rebased[len(rebased)-2]; mt.Type != EventMessageTokens || pinned[mt.MsgTokens.Seq] != "Drafted." {
		t.Fatalf("a message's token count follows it: %+v", mt.MsgTokens)
	}
}
