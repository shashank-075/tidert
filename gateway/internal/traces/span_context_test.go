package traces

import (
	"testing"

	"github.com/tidert/tidert/gateway/internal/db"
)

// The trace store computes what a call's prompt was made of when it writes the span, once.
func TestSpan_TheStoreAddsWhatThePromptWasMadeOf(t *testing.T) {
	calls := 0
	sp := FromUsage(db.UsageEvent{Model: "m", ContextParts: func() map[string]any { calls++; return map[string]any{"measured": false} }})
	if sp.Attributes["gateway.context"] != nil || calls != 0 {
		t.Fatalf("the span has its context before the store writes it: %v", sp.Attributes)
	}
	sp.finish()
	sp.finish()
	if calls != 1 || sp.Attributes["gateway.context"] == nil {
		t.Fatalf("computed %d times, attributes %v", calls, sp.Attributes)
	}
}
