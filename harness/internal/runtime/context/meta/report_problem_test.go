package meta

import (
	"strings"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
)

func TestReportProblem_AFullReportIsRecordedAndAnIncompleteOneSaysWhatIsMissing(t *testing.T) {
	full := map[string]any{"summary": "The draft tool refuses this promoter", "tried": "Answer the Lyon offer", "blocker": "Write this mail in English", "severity": "High"}
	if out := handleReportProblem(runtime.ToolInvocation{Args: full}); out.Status == "errored" || len(out.Parts) == 0 || !strings.Contains(out.Parts[0].Text, "recorded") {
		t.Fatalf("a full report was refused: %+v", out)
	}
	for name, args := range map[string]map[string]any{
		"no blocker":   {"summary": "x", "tried": "y", "severity": "low"},
		"bad severity": {"summary": "x", "tried": "y", "blocker": "z", "severity": "urgent"},
	} {
		if out := handleReportProblem(runtime.ToolInvocation{Args: args}); out.Status != "errored" || !strings.HasPrefix(out.Error, "report_problem: ") {
			t.Fatalf("%s: an incomplete report was accepted: %+v", name, out)
		}
	}
}
