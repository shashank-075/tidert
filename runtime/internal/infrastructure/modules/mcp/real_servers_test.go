package mcp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/pkg/module"
)

// Published servers, unmodified: what they answer is what any other server answers.
func TestRealServers_TheirAnswersReachTheAgentWholeAndOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and starts npm packages")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("hello from a file"), 0o600); err != nil {
		t.Fatal(err)
	}
	npx := func(args ...any) map[string]any {
		return map[string]any{"transport": "stdio", "command": "npx", "args": append([]any{"-y", "--silent"}, args...), "timeout": 60}
	}
	m := New()
	t.Cleanup(func() { m.pool.shutdown(context.Background()) })
	ctx := module.WithModuleConfig(t.Context(), map[string]any{"servers": map[string]any{
		"all":   npx("@modelcontextprotocol/server-everything@2.5.0", "stdio"),
		"files": npx("@modelcontextprotocol/server-filesystem@2.5.0", dir),
	}})
	call := func(name, args string) (tool.Result, map[string]any) {
		t.Helper()
		res, err := m.Invoke(ctx, name, []byte(args))
		if err != nil {
			t.Fatal(err)
		}
		data, _ := res.Data.(map[string]any)
		return res, data
	}

	if res, data := call("mcp_all__get-tiny-image", "{}"); len(res.OutputParts) != 2 || res.OutputParts[1].Mime != "image/png" || strings.Contains(res.OutputParts[0].Text, "iVBOR") {
		t.Errorf("the image: %d parts, %v", len(res.OutputParts), data)
	}
	if res, data := call("mcp_all__get-structured-content", `{"location":"New York"}`); !res.Success || data["structured"] != nil || !strings.Contains(text(data["output"]), "temperature") {
		t.Errorf("the structured data: %v", data)
	}
	if res, data := call("mcp_all__get-sum", `{"a":"x"}`); res.Success || data["status"] != "error" {
		t.Errorf("a refused argument: %v", data)
	}
	if res, data := call("mcp_files__read_text_file", `{"path":"`+filepath.Join(dir, "note.txt")+`"}`); !res.Success || data["output"] != "hello from a file" || data["structured"] != nil {
		t.Errorf("a file: %v", data)
	}
	if res, _ := call("mcp_files__read_text_file", `{"path":"/etc/hostname"}`); res.Success || !strings.Contains(res.Error, "Access denied") {
		t.Errorf("a file outside its folder: %+v", res)
	}
}
