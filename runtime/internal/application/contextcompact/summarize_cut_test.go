package contextcompact

import (
	"context"
	"testing"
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
