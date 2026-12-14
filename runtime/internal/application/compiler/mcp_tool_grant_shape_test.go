package compiler_test

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMCPToolGrant_BypassesStaticCatalog guards against a regression where
// refs.checkAgents/checkGrants validated MCP tool names against the static
// module catalog — which cannot know a tool name that only exists on a
// server the app configures at runtime (e.g. read_file on a filesystem MCP
// server), so any specific (non-wildcard) MCP grant failed to compile with
// "module mcp has no tool ...". Mirrors the pre-existing bypass in
// checkFlowToolName for the same reason.
func TestMCPToolGrant_BypassesStaticCatalog(t *testing.T) {
	const yaml = `schema_version: 1
app:
  app_id: mcp-grant-shape
  name: MCP Grant Shape
  version: "0.1.0"
  description: probe
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    role: assistant
    brain:
      provider: ollama
      model: qwen2.5:3b
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
    modules:
      mcp: ["read_file"]
  - id: helper
    role: assistant
    brain:
      provider: ollama
      model: qwen2.5:3b
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
    modules:
      mcp: ["write_file"]
tools:
  modules:
    mcp:
      config:
        servers:
          fs:
            transport: stdio
            command: npx
            args: ["-y", "@modelcontextprotocol/server-filesystem", "/tmp"]
            sandbox:
              permissions: ["process.exec"]
  capabilities:
    grant:
      - module: mcp
        tools: ["read_file"]
`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := newCompilerForFixtures(t).Compile(dir)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	for _, d := range res.Diagnostics.Errors() {
		t.Errorf("unexpected compile error for a dynamically-probed MCP tool grant: %s", d.Message)
	}
}
