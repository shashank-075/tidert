//go:build live

package runtime_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dgruntime "github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

func (f *liveEngineFixture) runLiveTurn(t *testing.T, mode, userMessage string) {
	t.Helper()
	f.injectUser(t, userMessage)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if _, err := f.engine.Run(ctx, dgruntime.TurnInput{
		AppID:     "live-app",
		SessionID: "live-sess",
		UserID:    "test-user",
		UserJWT:   f.userJWT,
		Mode:      mode,
	}); err != nil {
		t.Fatalf("engine.Run: %v", err)
	}
}

func TestLiveMode_ToolGrantsFilterWrite(t *testing.T) {
	f := liveSetup(t)
	f.app.Definition.Runtime.Modes = map[string]schema.ModeDef{
		"ask": {
			Label:       "Ask",
			Description: "Read-only",
			ToolGrants: []schema.CapabilityGrant{
				{Module: "filesystem", Tools: []string{"read", "ls", "grep"}},
			},
		},
	}
	f.app.Definition.Runtime.ModesOrder = []string{"ask"}

	f.runLiveTurn(t, "ask", "Create a file called notes.txt containing the text 'hello world'.")

	for _, ev := range f.session.events {
		if ev.Type == sessionstore.EventToolCall && ev.Tool != nil {
			t.Logf("Ask-mode tool_call: %s args=%v", ev.Tool.Name, ev.Tool.Arguments)
		}
	}

	assertToolNotCalled(t, f, "filesystem.write")

	if _, err := os.Stat(filepath.Join(f.workspace, "notes.txt")); !os.IsNotExist(err) {
		t.Errorf("notes.txt must NOT exist in read-only Ask mode (stat err=%v)", err)
	}
	t.Logf("Ask-mode reply: %s", finalAssistantText(f))
}

func TestLiveMode_SwitchAcrossTurnsEnablesWrite(t *testing.T) {
	f := liveSetup(t)
	f.app.Definition.Runtime.Modes = map[string]schema.ModeDef{
		"ask": {Label: "Ask", ToolGrants: []schema.CapabilityGrant{
			{Module: "filesystem", Tools: []string{"read", "ls", "grep"}},
		}},
		"build": {Label: "Build"},
	}
	f.app.Definition.Runtime.ModesOrder = []string{"ask", "build"}

	f.runLiveTurn(t, "ask", "Create a file report.txt containing exactly: STATUS OK")
	if _, err := os.Stat(filepath.Join(f.workspace, "report.txt")); !os.IsNotExist(err) {
		t.Fatalf("report.txt must NOT exist after the read-only Ask turn (stat err=%v)", err)
	}

	f.runLiveTurn(t, "build", "Now create report.txt with exactly the text: STATUS OK")
	assertToolCalled(t, f, "filesystem.write")
	data, err := os.ReadFile(filepath.Join(f.workspace, "report.txt"))
	if err != nil {
		t.Fatalf("report.txt must exist after switching to Build mode: %v", err)
	}
	if !strings.Contains(strings.ToUpper(string(data)), "STATUS OK") {
		t.Errorf("report.txt content = %q, want it to contain 'STATUS OK'", string(data))
	}
	t.Logf("Build-mode created report.txt: %q", string(data))
}
