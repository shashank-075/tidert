package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

func TestBound_AnAgentWithoutAFileToolGetsNoFileItCannotOpen(t *testing.T) {
	wd := t.TempDir()
	big := "HEAD" + strings.Repeat("x", toolSpillThresholdBytes+80_000) + "TAIL"
	parts := []sessionstore.MessagePart{{Type: "text", Text: big}}
	got, changed := boundOversizedToolResult(wd, "c1", "mcp_acme__list_orders", parts, false)
	if !changed || len(got) != 1 {
		t.Fatalf("an oversized result is bounded: %v %d", changed, len(got))
	}
	text := got[0].Text
	if !strings.HasPrefix(text, "HEAD") || !strings.HasSuffix(text, "TAIL") {
		t.Error("the head and the tail stay")
	}
	if len(text) > toolSpillHeadBytes+toolSpillTailBytes+1024 {
		t.Errorf("the bounded result is %d bytes", len(text))
	}
	if strings.Contains(text, toolSpillDir) || !strings.Contains(text, "ask the tool for less") {
		t.Errorf("no path to a file the agent cannot read, and a way forward: %q", text[toolSpillHeadBytes:len(text)-toolSpillTailBytes])
	}
	if _, err := os.Stat(filepath.Join(wd, toolSpillDir)); !os.IsNotExist(err) {
		t.Error("no file is written for an agent that cannot read it")
	}
}

func TestBound_AnAgentWithAFileToolStillGetsTheFullOutputInAFile(t *testing.T) {
	wd := t.TempDir()
	parts := []sessionstore.MessagePart{{Type: "text", Text: strings.Repeat("y", toolSpillThresholdBytes+10)}}
	got, changed := boundOversizedToolResult(wd, "c2", "bash", parts, true)
	if !changed || !strings.Contains(got[0].Text, toolSpillDir) {
		t.Fatal("the full output is spilled to a file the agent can read")
	}
	small := []sessionstore.MessagePart{{Type: "text", Text: "small"}}
	if out, changed := boundOversizedToolResult(wd, "c3", "bash", small, false); changed || out[0].Text != "small" {
		t.Error("a small result passes untouched")
	}
}

func TestCanReadSpilledFiles(t *testing.T) {
	if canReadSpilledFiles([]llm.ToolSpec{{Name: "mcp_acme__list_orders"}}) {
		t.Error("an agent with host tools only cannot read the workdir")
	}
	if !canReadSpilledFiles([]llm.ToolSpec{{Name: "x"}}, []llm.ToolSpec{{Name: "filesystem.read"}}) {
		t.Error("filesystem.read reads the workdir")
	}
}

func TestBound_ALongTextBesideAnImageIsBoundedAndTheImageStays(t *testing.T) {
	parts := []sessionstore.MessagePart{
		{Type: "text", Text: strings.Repeat("x", toolSpillThresholdBytes+80_000)},
		{Type: "image", Blob: &sessionstore.BlobRef{Hash: "h", Mime: "image/png"}},
	}
	got, changed := boundOversizedToolResult(t.TempDir(), "c1", "mcp_acme__chart", parts, false)
	if !changed || len(got) != 2 || len(got[0].Text) > toolSpillThresholdBytes || got[1].Blob == nil {
		t.Fatalf("changed %v, %d parts", changed, len(got))
	}
}
