package runtime_test

import (
	"context"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
)

// The measure of a session at rest is the request its next call sends, as the provider counts it.
func TestMeasureContext_AtRestItIsTheNextRequest(t *testing.T) {
	for _, app := range []struct {
		name  string
		model string
	}{{"public tokenizer", "gpt-4o-mini"}, {"provider-only tokenizer", "claude-sonnet-5-5"}} {
		t.Run(app.name, func(t *testing.T) {
			sid := "sess-measure-" + app.model
			sess := newProjectingSessions(sid)
			seedLongConversation(t, sess, sid, 40, "and the deposit?")
			lc := &ceilingLLM{lastAsk: "and the deposit?"}
			a := realDispatchApp()
			a.Definition.Agents[0].Brain.Model = app.model
			e := newEngine(t, &stubApps{app: a}, sess, lc)
			e.ModelWindowLookup = func(string) int { return 200_000 }
			if _, ok := e.MeasureContext(sid, app.model); ok {
				t.Fatal("no request was prepared yet: there is nothing to measure with")
			}
			for turn := range 4 {
				if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
					t.Fatal(err)
				}
				m, ok := e.MeasureContext(sid, app.model)
				if !ok {
					t.Fatal("a session that ran a turn is measured")
				}
				if _, other := e.MeasureContext(sid, "another-model"); other {
					t.Fatal("a measure made for another model is not this one")
				}
				appendUserMsg(t, sess, sid, "and then?")
				if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
					t.Fatal(err)
				}
				sent := lc.sizes[len(lc.sizes)-1]
				gap := float64(m.Total-sent) / float64(sent)
				t.Logf("turn %d: measured %d at rest, the provider counted %d before the new message (%+.2f%%), exact %v", turn, m.Total, sent, gap*100, m.Exact)
				if m.System+m.Tools+m.Messages != m.Total || m.Messages <= 0 {
					t.Fatalf("the parts %d+%d+%d are not the total %d", m.System, m.Tools, m.Messages, m.Total)
				}
				if turn > 0 && (gap > 0.01 || gap < -0.03) {
					t.Fatalf("the measure at rest is %d, the next request %d without its new message: off by %+.2f%%", m.Total, sent, gap*100)
				}
			}
		})
	}
}
