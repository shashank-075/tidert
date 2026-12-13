package injection_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime/context/injection"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
)

var updateSnapshot = flag.Bool("update", false, "rewrite the bifrost tool specs snapshot")

// The bifrost schema tests cannot import the harness, so they read its built-in tools from
// this snapshot.
const toolSpecsSnapshot = "../../../../../runtime/internal/infrastructure/llm/bifrost/testdata/harness_tool_specs.json"

func TestToolSpecsSnapshotIsCurrent(t *testing.T) {
	var specs []llm.ToolSpec
	for _, group := range [][]llm.ToolSpec{
		injection.CallAppSpec(), injection.AskAgentSpec(), injection.ReplySpec(), injection.AskUserSpec(),
		injection.RequestConnectionSpec(), injection.RequestSecretSpec(), injection.ReportProblemSpec(), injection.UseSkillSpec(),
		injection.MemoryToolSpecs(), injection.AgentToolSpec(), {injection.KnowledgeSearchTool()},
	} {
		specs = append(specs, group...)
	}
	want, err := json.MarshalIndent(specs, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if *updateSnapshot {
		if err := os.WriteFile(toolSpecsSnapshot, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(toolSpecsSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is stale; run go test -run TestToolSpecsSnapshotIsCurrent ./internal/runtime/context/injection/ -args -update in harness", toolSpecsSnapshot)
	}
}
