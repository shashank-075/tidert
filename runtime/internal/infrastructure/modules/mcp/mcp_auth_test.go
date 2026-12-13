package mcp

import (
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/pkg/module"
)

func TestApplyServerAuth_EnvToken(t *testing.T) {
	m := New()
	sc := schema.MCPServerConfig{Transport: "stdio", Command: "mcp-notion",
		Auth: &schema.MCPAuthConfig{Type: "oauth2", Provider: "notion", EnvTokenVar: "NOTION_API_KEY"}}
	ac := module.AuthContext{Provider: "notion", Token: "ntn_secret"}
	spec := m.applyServerAuth(connectSpec{Transport: "stdio"}, sc, ac)
	if spec.Env["NOTION_API_KEY"] != "ntn_secret" {
		t.Fatalf("token not injected into the declared env var: %+v", spec.Env)
	}
}

func TestApplyServerAuth_HTTPUntouched(t *testing.T) {
	m := New()
	spec := m.applyServerAuth(connectSpec{Transport: "streamable_http", URL: "http://x"},
		schema.MCPServerConfig{Transport: "streamable_http"}, module.AuthContext{Token: "t"})
	if len(spec.Env) != 0 {
		t.Errorf("http transport must not get env injection, got %+v", spec.Env)
	}
}
