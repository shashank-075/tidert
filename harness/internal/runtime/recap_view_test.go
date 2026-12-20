package runtime

import (
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

// The facts of a recap used to be taken out of it as soon as one of them was remembered elsewhere: the others were then
// nowhere in front of the model.
func TestViewMessages_TheFactsOfTheRecapReachTheModel(t *testing.T) {
	snap := sessionstore.SessionSnapshot{
		Facts:             []string{"Invoice INV-2291 is paid"},
		Messages:          []sessionstore.Message{{Seq: 9, Role: "user", Content: "and then?"}},
		ContextCompaction: &sessionstore.ContextCompactionState{CutoffSeq: 8, Strategy: "summarize", Summary: "KEY FACTS:\n- Invoice INV-2291 is paid\n- The artist never travels without her violin\nOPEN ITEMS: none"},
	}
	view := (&Engine{}).viewMessages(snap, schema.Brain{}, 0)
	if len(view) != 2 || !strings.Contains(view[0].Content, "never travels without her violin") {
		t.Fatalf("the model reads the whole recap: %+v", view)
	}
}
