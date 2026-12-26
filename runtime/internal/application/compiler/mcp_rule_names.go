package compiler

import (
	"fmt"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/position"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

func checkMCPRuleToolNames(entry string, def *schema.AppDefinition, bag *diagnostic.Bag) {
	if def.Tools == nil || def.Tools.Capabilities == nil {
		return
	}
	caps := def.Tools.Capabilities
	lists := []struct {
		name  string
		rules []schema.CapabilityGrant
	}{
		{"grant", caps.Grant},
		{"approve", caps.Approve},
		{"deny", caps.Deny},
		{"hidden_actions", caps.HiddenActions},
	}
	if caps.Visitors != nil {
		lists = append(lists, struct {
			name  string
			rules []schema.CapabilityGrant
		}{"visitors.allow", caps.Visitors.Allow})
	}
	for _, l := range lists {
		for i, r := range l.rules {
			if r.Module != "mcp" {
				continue
			}
			for field, names := range map[string][]string{"tools": r.Tools, "actions": r.Actions} {
				for j, n := range names {
					server, tool, ok := splitFullMCPName(n)
					if !ok {
						continue
					}
					path := fmt.Sprintf("tools.capabilities.%s.%d.%s.%d", l.name, i, field, j)
					bag.Add(diagnostic.Warningf(diagnostic.CodeRuleToolNeverMatches, position.Pos{File: entry},
						"%s: %q never matches: name a tool of MCP server %q by its own name, %q",
						path, n, server, tool).WithPath(path))
				}
			}
		}
	}
}

func splitFullMCPName(n string) (server, tool string, ok bool) {
	rest, found := strings.CutPrefix(n, "mcp_")
	if !found {
		return "", "", false
	}
	for _, sep := range []string{"__", "."} {
		if s, t, cut := strings.Cut(rest, sep); cut && s != "" && t != "" {
			return s, t, true
		}
	}
	return "", "", false
}
