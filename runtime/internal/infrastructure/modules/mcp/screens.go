package mcp

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/pkg/module"
)

const (
	screensExtension = "io.modelcontextprotocol/ui"
	screenMIME       = "text/html;profile=mcp-app"
	screenScheme     = "ui://"

	forModel  = "model"
	forScreen = "app"
)

// uiOf reads what a tool says of its screen: the resource to show, and who may call the tool.
func uiOf(t *mcpsdk.Tool) (uri string, visibility []any) {
	ui, _ := t.Meta["ui"].(map[string]any)
	uri = text(ui["resourceUri"])
	if uri == "" {
		uri = text(t.Meta["ui/resourceUri"])
	}
	if !strings.HasPrefix(uri, screenScheme) {
		uri = ""
	}
	return uri, list(ui["visibility"])
}

// callableBy says whether the agent, or a screen, may call a tool. A tool that names nobody is open to both.
func callableBy(t *mcpsdk.Tool, who string) bool {
	_, visibility := uiOf(t)
	return len(visibility) == 0 || slices.Contains(visibility, any(who))
}

// refusedCaller is the reason a call may not reach its tool, or nothing. A tool the server did not list is left to the
// server, except for a screen, which only calls the tools opened to it.
func (p *pool) refusedCaller(key, name string, screen bool) string {
	t := p.toolOf(key, name)
	switch {
	case screen && (t == nil || !callableBy(t, forScreen)):
		return fmt.Sprintf("The tool %q cannot be called by a screen.", name)
	case !screen && t != nil && !callableBy(t, forModel):
		return fmt.Sprintf("The tool %q is only for the screen of its server.", name)
	}
	return ""
}

// screenOf is the screen that shows a result, with that result as the server wrote it.
func (p *pool) screenOf(key, name string, res *mcpsdk.CallToolResult) map[string]any {
	t := p.toolOf(key, name)
	if t == nil {
		return nil
	}
	uri, _ := uiOf(t)
	if uri == "" {
		return nil
	}
	return map[string]any{"uri": uri, "result": res}
}

func asWritten(v any) tool.Result {
	raw, err := json.Marshal(v)
	if err != nil {
		return failResult(err)
	}
	return tool.Result{Success: true, Data: string(raw)}
}

func withScreen(res tool.Result, screen map[string]any) tool.Result {
	if screen != nil {
		res.Metadata = map[string]any{module.ScreenKey: screen}
	}
	return res
}
