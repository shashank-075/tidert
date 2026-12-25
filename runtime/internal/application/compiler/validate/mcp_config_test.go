package validate

import (
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

func runMCP(cfg, cons map[string]any) *diagnostic.Bag {
	bag := diagnostic.NewBag()
	def := &schema.AppDefinition{
		Tools: &schema.ToolsBlock{
			Modules: map[string]schema.ModuleBlock{
				"mcp": {Config: cfg, Constraints: cons},
			},
		},
	}
	CheckMCPConfig("app.yaml", def, bag)
	return bag
}

func TestCheckMCPConfigValid(t *testing.T) {
	bag := runMCP(map[string]any{
		"servers": map[string]any{
			"memory": map[string]any{},
			"custom": map[string]any{"transport": "stdio", "command": "/bin/x", "timeout": 30},
			"remote": map[string]any{"transport": "streamable_http", "url": "https://x.example.com/mcp"},
		},
	}, map[string]any{"allowed_servers": []any{"memory", "custom", "remote"}})
	if n := len(bag.Errors()); n != 0 {
		t.Fatalf("valid config produced %d errors: %v", n, bag.Errors())
	}
}

func TestCheckMCPConfigErrors(t *testing.T) {
	srv := func(m map[string]any) map[string]any { return map[string]any{"servers": map[string]any{"custom": m}} }
	cases := []struct {
		name string
		cfg  map[string]any
		cons map[string]any
		code diagnostic.Code
	}{
		{"bad_transport", srv(map[string]any{"transport": "ftp", "command": "x"}), nil, diagnostic.CodeBadEnum},
		{"stdio_missing_command", srv(map[string]any{"transport": "stdio"}), nil, diagnostic.CodeMissingRequired},
		{"http_missing_url", srv(map[string]any{"transport": "http"}), nil, diagnostic.CodeMissingRequired},
		{"bad_server_id", map[string]any{"servers": map[string]any{"Bad_ID": map[string]any{}}}, nil, diagnostic.CodeBadRegex},
		{"unknown_top_field", map[string]any{"servers": map[string]any{}, "bogus": 1}, nil, diagnostic.CodeUnknownField},
		{"timeout_range", srv(map[string]any{"transport": "stdio", "command": "x", "timeout": 500}), nil, diagnostic.CodeOutOfRange},
		{"unknown_allowed_server", map[string]any{"servers": map[string]any{"memory": map[string]any{}}}, map[string]any{"allowed_servers": []any{"ghost"}}, diagnostic.CodeUnknownMCPServer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bag := runMCP(tc.cfg, tc.cons)
			if len(bag.ByCode(tc.code)) == 0 {
				t.Fatalf("expected code %s, got: %v", tc.code, bag.Errors())
			}
		})
	}
}

func TestCheckMCPConfig_AServerWhoseToolsCannotBeNamedIsReported(t *testing.T) {
	for id, reported := range map[string]bool{"my__shop": true, "shop_": true, "my_shop": false} {
		bag := runMCP(map[string]any{"servers": map[string]any{
			id: map[string]any{"transport": "streamable_http", "url": "https://x.example.com/mcp"},
		}}, nil)
		if got := len(bag.ByCode(diagnostic.CodeUnreachableServer)) > 0; got != reported || len(bag.Errors()) != 0 {
			t.Errorf("%s: reported %v, want %v; errors %v", id, got, reported, bag.Errors())
		}
	}
}
