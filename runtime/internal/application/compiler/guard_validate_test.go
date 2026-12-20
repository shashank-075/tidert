package compiler_test

import (
	"strings"
	"testing"
)

func guardYAML(body string) string { return "  guard:\n" + body }

func TestGuard_AValidGuardCompiles(t *testing.T) {
	bag := compileSecurity(t, guardYAML(`    mode: observe
    authorized_by: [user, trigger]
    on_failure: block
    rules:
      - id: files
        tools: [filesystem.write, "filesystem.e*", workspace.read, "*.delete_*", "mcp_crm.void_invoice"]
        agents: [main]
        when: "It writes outside the project"
        then: block
      - {id: risky, min_risk: high, unless: never, when: "It cannot be undone"}
`))
	if bag.HasErrors() {
		t.Fatalf("want no error, got:\n%s", formatDiags(bag))
	}
}

func TestGuard_WhatWouldNotProtectIsRefused(t *testing.T) {
	for name, c := range map[string]struct{ body, want string }{
		"no rules":         {"    mode: enforce\n", "has no rules"},
		"no tools":         {"    rules:\n      - {id: r}\n", "covers no tool"},
		"no id":            {"    rules:\n      - {tools: [filesystem.write]}\n", "needs an id"},
		"same id twice":    {"    rules:\n      - {id: r, tools: [filesystem.write]}\n      - {id: r, tools: [filesystem.read]}\n", "already used"},
		"unknown tool":     {"    rules:\n      - {id: r, tools: [filesystem.wite]}\n", `has no tool "wite"`},
		"unknown module":   {"    rules:\n      - {id: r, tools: [filesytem.write]}\n", `unknown module "filesytem"`},
		"pattern of none":  {"    rules:\n      - {id: r, tools: [\"filesystem.zz*\"]}\n", `has no tool "zz*"`},
		"bare name":        {"    rules:\n      - {id: r, tools: [write]}\n", "write module.tool"},
		"a meta-tool":      {"    rules:\n      - {id: r, tools: [context_builder.execute_tool]}\n", "never judges"},
		"unknown agent":    {"    rules:\n      - {id: r, tools: [filesystem.write], agents: [boss]}\n", `unknown agent "boss"`},
		"stops everything": {"    rules:\n      - {id: r, tools: [filesystem.write], unless: never}\n", "stops every call"},
		"bad effect":       {"    rules:\n      - {id: r, tools: [filesystem.write], then: allow}\n", `invalid value "allow"`},
		"bad risk":         {"    rules:\n      - {id: r, min_risk: huge}\n", `invalid value "huge"`},
		"bad speaker":      {"    authorized_by: [everyone]\n    rules:\n      - {id: r, tools: [filesystem.write]}\n", `invalid value "everyone"`},
		"bad threshold":    {"    rules:\n      - {id: r, tools: [filesystem.write], unless_threshold: 1}\n", "between 0 and 1"},
		"unknown setting":  {"    rules:\n      - {id: r, tools: [filesystem.write], whenn: x}\n", `unknown field "whenn"`},
	} {
		bag := compileSecurity(t, guardYAML(c.body))
		if got := formatDiags(bag); !bag.HasErrors() || !strings.Contains(got, c.want) {
			t.Errorf("%s: want an error with %q, got:\n%s", name, c.want, got)
		}
	}
}
