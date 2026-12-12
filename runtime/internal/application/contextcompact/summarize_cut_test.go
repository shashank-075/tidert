package contextcompact

import (
	"context"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func TestSummarizeAt_SummarizesExactlyTheCutItIsGiven(t *testing.T) {
	s := &stubSummarizer{out: "the agent did A"}
	res := SummarizeAt(context.Background(), twelveMsgs(), 10, s, 1024, "goal", "")
	if res.Dropped != 10 || s.seen != 10 {
		t.Fatalf("dropped %d, summarizer saw %d, want the 10 messages before the cut", res.Dropped, s.seen)
	}
	if res.CutoffSeq != 10 {
		t.Errorf("cutoff = %d, want 10", res.CutoffSeq)
	}
}

func TestSummarize_ANewSummaryThatForgetsAnOldFactIsKeptNextToIt(t *testing.T) {
	prior := frameHandoff("KEY FACTS: invoice INV-4471 is paid; contract CT-2290 signed")
	s := &stubSummarizer{out: "KEY FACTS: the user moved the meeting to MTG-0912 on Friday"}
	msgs := []sessionstore.Message{userMsg(1, "move the meeting to MTG-0912 on Friday")}
	msgs = append(msgs, twelveMsgs()[1:]...)
	res := Summarize(context.Background(), msgs, 4, s, 1024, "goal", prior)
	for _, want := range []string{"INV-4471", "CT-2290", "MTG-0912"} {
		if !strings.Contains(res.Summary, want) {
			t.Errorf("summary lost %s:\n%s", want, res.Summary)
		}
	}
	if strings.Count(res.Summary, "<recap>") != 1 {
		t.Errorf("summary must stay one framed recap:\n%s", res.Summary)
	}
}

func TestSummarize_AShortNewSummaryDoesNotEraseTheNewTurns(t *testing.T) {
	prior := frameHandoff(strings.Repeat("the user prefers short answers and works on the quarterly report. ", 20))
	s := &stubSummarizer{out: "the user decided to drop the Berlin office from the report"}
	res := Summarize(context.Background(), twelveMsgs(), 4, s, 1024, "goal", prior)
	if !strings.Contains(res.Summary, "drop the Berlin office") {
		t.Fatalf("what happened since the last recap was thrown away:\n%s", res.Summary)
	}
	if !strings.Contains(res.Summary, "quarterly report") {
		t.Fatalf("the earlier recap was lost:\n%s", res.Summary)
	}
}
