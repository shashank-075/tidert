package mcp

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

type ProbeInput struct {
	Transport string
	Command   string
	Args      []string
	Env       map[string]string
	URL       string
	Headers   map[string]string
	Timeout   time.Duration
}

type ToolInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type ProbeResult struct {
	OK        bool       `json:"ok"`
	ToolCount int        `json:"tool_count"`
	ToolNames []string   `json:"tool_names"`
	Tools     []ToolInfo `json:"tools,omitempty"`
	Error     string     `json:"error,omitempty"`
}

func ProbeConfig(ctx context.Context, in ProbeInput) ProbeResult {
	spec := connectSpec{
		Transport: normTransport(in.Transport),
		Command:   in.Command,
		Args:      in.Args,
		Env:       in.Env,
		URL:       in.URL,
		Headers:   in.Headers,
		Timeout:   in.Timeout,
	}
	if spec.Timeout == 0 {
		spec.Timeout = defaultTimeout
	}
	c, err := dial(ctx, spec)
	if err != nil {
		return ProbeResult{OK: false, Error: err.Error()}
	}
	// Same SDK limitation as ProbeCallTool: a stuck list_tools would hang
	// this past capTimeout with a plain context.WithTimeout, wedging "Test
	// connection" in a client indefinitely.
	tools, err := callWithDeadline(ctx, capTimeout, func(c2 context.Context) ([]*mcpsdk.Tool, error) {
		return c.listTools(c2)
	})
	closeConn(c, err)
	if err != nil {
		return ProbeResult{OK: false, Error: err.Error()}
	}
	infos := make([]ToolInfo, 0, len(tools))
	for _, t := range tools {
		if t != nil {
			infos = append(infos, ToolInfo{Name: t.Name, Description: t.Description})
		}
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].Name < infos[j].Name })
	names := make([]string, len(infos))
	for i, t := range infos {
		names[i] = t.Name
	}
	return ProbeResult{OK: true, ToolCount: len(infos), ToolNames: names, Tools: infos}
}

// ProbeCallInput describes a one-shot, unsaved-config tool call: dial, call,
// disconnect - the same throwaway connection style as ProbeConfig, so a user
// can try a tool from a client before ever adding the server to the app.
type ProbeCallInput struct {
	ProbeInput
	Tool     string
	ToolArgs map[string]any
}

type ProbeCallResult struct {
	OK         bool   `json:"ok"`
	Output     string `json:"output,omitempty"`
	IsError    bool   `json:"is_error,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

func ProbeCallTool(ctx context.Context, in ProbeCallInput) ProbeCallResult {
	spec := connectSpec{
		Transport: normTransport(in.Transport),
		Command:   in.Command,
		Args:      in.Args,
		Env:       in.Env,
		URL:       in.URL,
		Headers:   in.Headers,
		Timeout:   in.Timeout,
	}
	if spec.Timeout == 0 {
		spec.Timeout = defaultTimeout
	}
	start := time.Now()
	c, err := dial(ctx, spec)
	if err != nil {
		return ProbeCallResult{OK: false, Error: err.Error()}
	}
	// A plain context.WithTimeout here does not reliably cut off a slow or
	// stuck server: the underlying MCP SDK does not always honor ctx
	// cancellation while blocked on a response (confirmed empirically - see
	// the same fix in module.go's Invoke). callWithDeadline races the result
	// against the deadline so this "Try it" request always returns, instead
	// of hanging a client on a server that never replies.
	res, err := callWithDeadline(ctx, capTimeout, func(c2 context.Context) (*mcpsdk.CallToolResult, error) {
		return c.callTool(c2, in.Tool, in.ToolArgs)
	})
	closeConn(c, err)
	dur := time.Since(start).Milliseconds()
	if err != nil {
		return ProbeCallResult{OK: false, Error: err.Error(), DurationMS: dur}
	}
	parts := splitContent(res.Content)
	out := parts.text
	if out == "" && res.IsError {
		out = fmt.Sprintf("tool %q reported an error (non-text result)", in.Tool)
	}
	return ProbeCallResult{OK: !res.IsError, Output: out, IsError: res.IsError, DurationMS: dur}
}

// closeConn closes an ephemeral probe connection. On a real timeout the
// orphaned goroutine inside callWithDeadline may still be blocked in the SDK
// past the deadline - c.close() can itself block waiting on that same stuck
// call, which would silently re-introduce the hang callWithDeadline exists
// to avoid (the caller's HTTP response would only return once the goroutine
// finally unblocks, not at capTimeout). Close in the background instead;
// only a clean, already-finished call gets closed synchronously.
func closeConn(c *conn, callErr error) {
	if errors.Is(callErr, errCallTimeout) {
		go func() {
			defer safego.Recover("mcp.closeConn")
			_ = c.close()
		}()
		return
	}
	_ = c.close()
}
