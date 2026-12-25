package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/module"
)

// The example servers of the MCP Apps project, unmodified: what they show is what any other server shows.
func TestScreensRealServers_TheirPagesAreReadAndTheirHiddenToolsStayHidden(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and starts npm packages")
	}
	for _, s := range []struct {
		pkg    string
		hidden bool
	}{{"@modelcontextprotocol/server-debug@2.2.0", true}, {"@modelcontextprotocol/server-map@2.2.0", false}} {
		t.Run(s.pkg, func(t *testing.T) {
			m := New()
			t.Cleanup(func() { m.pool.shutdown(context.Background()) })
			ctx := module.WithModuleConfig(t.Context(), map[string]any{"servers": map[string]any{"shop": map[string]any{
				"transport": "stdio", "command": "npx", "args": []any{"-y", "--silent", s.pkg, "--stdio"}, "screens": true, "timeout": 60,
			}}})
			hidden := 0
			var shown []string
			for _, spec := range m.LiveTools(ctx) {
				if spec.Internal {
					hidden++
				} else {
					shown = append(shown, spec.Name)
				}
			}
			if len(shown) == 0 || (hidden > 0) != s.hidden {
				t.Fatalf("shown %v, hidden %d", shown, hidden)
			}
			pages := 0
			for _, name := range shown {
				res := invoke(t, m, ctx, strings.TrimPrefix(name, "mcp_shop__"), "{}")
				screen, _ := res.Metadata[module.ScreenKey].(map[string]any)
				if screen == nil {
					continue
				}
				args, _ := json.Marshal(map[string]any{"uri": screen["uri"]})
				page, _ := invoke(t, m, module.WithScreenCall(ctx), "read_resource", string(args)).Data.(string)
				var read struct {
					Contents []struct{ MimeType, Text string }
				}
				if err := json.Unmarshal([]byte(page), &read); err != nil || len(read.Contents) != 1 || read.Contents[0].MimeType != screenMIME || !strings.Contains(strings.ToLower(read.Contents[0].Text), "<html") {
					t.Fatalf("%s: %v, %d bytes", name, err, len(page))
				}
				t.Logf("%s shows %v, %d bytes", name, screen["uri"], len(read.Contents[0].Text))
				pages++
			}
			if pages == 0 {
				t.Fatalf("no page among %v", shown)
			}
		})
	}
}
