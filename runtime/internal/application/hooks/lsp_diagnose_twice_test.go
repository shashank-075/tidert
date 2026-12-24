package hooks_test

import (
	"context"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/hooks"
)

func TestLSPDiagnose_TwoHooksAttachTheDiagnosticsOnce(t *testing.T) {
	fc := &fakeCaller{result: `{"path":"config.json","count":1,"errors":1,"warnings":0,"ok":false,"diagnostics":[{"line":1,"column":18,"severity":"error","message":"invalid character"}]}`}
	own := hooks.LSPDiagnoseHooks()[0]
	own.ID = "lint_after_write"
	e := newEngineSync(append(hooks.LSPDiagnoseHooks(), own), hooks.ActionDeps{Caller: fc})

	result := map[string]any{"text": "config.json created", "status": "completed"}
	e.Fire(context.Background(), schema.HookEventToolEnd, nil,
		hooks.Payload{ToolName: "filesystem.write", ToolArgs: map[string]any{"path": "config.json"}, ToolResult: result})

	txt, _ := result["text"].(string)
	if n := strings.Count(txt, "[lsp]"); n != 1 {
		t.Fatalf("diagnostics attached %d times, want once: %q", n, txt)
	}
}
