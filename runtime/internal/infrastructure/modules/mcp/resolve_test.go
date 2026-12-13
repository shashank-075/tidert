package mcp

import (
	"context"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

func resolveFromRaw(t *testing.T, id string, raw map[string]any) (connectSpec, bool) {
	t.Helper()
	servers, _ := schema.NormalizeServers(map[string]any{id: raw})
	m := New()
	return m.resolveServer(context.Background(), id, servers[id])
}

func TestResolve_ExplicitConfig(t *testing.T) {
	spec, ok := resolveFromRaw(t, "anything", map[string]any{
		"command": "my-server", "args": []any{"--flag"},
	})
	if !ok || spec.Command != "my-server" {
		t.Fatalf("explicit config should pass through: %+v", spec)
	}
}

func TestResolve_UnknownBareRefSkipped(t *testing.T) {
	if _, ok := resolveFromRaw(t, "totally-unknown-xyz", map[string]any{}); ok {
		t.Fatal("unknown bare ref must not resolve")
	}
}

func TestResolve_ExplicitEnvAndArgs(t *testing.T) {
	spec, ok := resolveFromRaw(t, "github", map[string]any{
		"command": "npx",
		"args":    []any{"-y", "@modelcontextprotocol/server-github"},
		"env":     map[string]any{"GITHUB_PERSONAL_ACCESS_TOKEN": "TKN"},
	})
	if !ok {
		t.Fatal("resolve")
	}
	if spec.Env["GITHUB_PERSONAL_ACCESS_TOKEN"] != "TKN" || len(spec.Args) != 2 {
		t.Fatalf("explicit env and args not kept: %+v", spec)
	}
}
