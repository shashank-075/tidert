package contextcompact

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/tokencount"
)

func roundMessages(round int) []sessionstore.Message {
	var msgs []sessionstore.Message
	for i := 0; i < 10; i++ {
		msgs = append(msgs, sessionstore.Message{Seq: uint64(round*100 + i + 1), Role: "user",
			Content: fmt.Sprintf("invoice INV-%d-%d of %d EUR for order ORD-%d%d", round, i, 1000+round*10+i, round, i)})
	}
	return msgs
}

func TestRecap_StaysWithinSummaryMaxTokensAfterManyCompactions(t *testing.T) {
	const maxTokens = 400
	s := &stubSummarizer{out: "KEY FACTS: the user keeps ordering paper."}
	prior := ""
	for round := 1; round <= 30; round++ {
		res := SummarizeAt(context.Background(), roundMessages(round), 8, s, maxTokens, "goal", prior)
		recap := unframeHandoff(res.Summary)
		if tokencount.NearestCount(recap, "gpt-4o") > maxTokens {
			t.Fatalf("after %d compactions the recap takes %d tokens, above summary_max_tokens %d", round, tokencount.NearestCount(recap, "gpt-4o"), maxTokens)
		}
		prior = res.Summary
	}
}

func TestRecap_MissingFactsAreStillAddedWhenThereIsRoom(t *testing.T) {
	s := &stubSummarizer{out: "KEY FACTS: the user ordered paper."}
	res := SummarizeAt(context.Background(), roundMessages(1), 8, s, 2048, "goal", "")
	if !strings.Contains(strings.ToLower(res.Summary), "inv-1-0") {
		t.Fatalf("with room left, a fact the summary forgot is kept verbatim:\n%s", res.Summary)
	}
}

func TestRecap_WithRecallNothingIsAppendedSinceTheLogBringsFactsBack(t *testing.T) {
	s := &stubSummarizer{out: "KEY FACTS: the user ordered paper."}
	res := SummarizeAt(context.Background(), roundMessages(1), 8, s, 2048, "goal", "", SummaryOptions{FactsRecalled: true})
	if strings.Contains(res.Summary, "ADDITIONAL FACTS") || !strings.Contains(res.Summary, "the user ordered paper") {
		t.Fatalf("with recall on, the recap is the model's summary alone:\n%s", res.Summary)
	}
}

func TestRecap_AnOversizedRecapFromBeforeIsReplacedAtTheNextCompaction(t *testing.T) {
	giant := frameHandoff("KEY FACTS: " + strings.Repeat("contract CT-2290 renewed; ", 20000))
	s := &stubSummarizer{out: "KEY FACTS: contract renewed, the user ordered paper."}
	res := SummarizeAt(context.Background(), roundMessages(1), 8, s, 2048, "goal", giant)
	if tokencount.NearestCount(unframeHandoff(res.Summary), "gpt-4o") > 2048 {
		t.Fatalf("a recap of %d bytes kept growing instead of being replaced by the new summary (%d bytes)", len(giant), len(res.Summary))
	}
}
