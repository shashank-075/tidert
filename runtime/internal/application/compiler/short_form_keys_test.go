package compiler_test

import (
	"strings"
	"testing"
)

const shortFormTail = `  - id: helper
    role: specialist
    specialty: helps
    brain:
      provider: ollama
      model: qwen2.5:3b
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
tools:
  modules:
    filesystem: {}
    agent_spawn: {}
`

func shortFormApp(mainExtra, capabilities string) string {
	head := strings.Replace(misplacedHead, "  - id: main\n", "  - id: main\n    role: coordinator\n"+mainExtra, 1)
	return head + shortFormTail + "  capabilities:\n    default_policy: auto\n" + capabilities
}

func TestShortFormEntries_AnUnknownKeyIsRefused(t *testing.T) {
	cases := map[string]struct{ body, path, key string }{
		"a grant entry": {
			shortFormApp("    delegate_to: [helper]\n", "    grant:\n      - module: agent_spawn\n      - module: filesystem\n        actions: [write]\n        policy: ask\n"),
			"tools.capabilities.grant[1]", "policy",
		},
		"an approve entry": {
			shortFormApp("    delegate_to: [helper]\n", "    grant:\n      - module: agent_spawn\n    approve:\n      - module: filesystem\n        actons: [write]\n"),
			"tools.capabilities.approve[0]", "actons",
		},
		"a deny entry": {
			shortFormApp("    delegate_to: [helper]\n", "    grant:\n      - module: agent_spawn\n    deny:\n      - module: filesystem\n        actions: [write]\n        why: no\n"),
			"tools.capabilities.deny[0]", "why",
		},
		"a delegate_to entry": {
			shortFormApp("    delegate_to:\n      - id: helper\n        instruction: always\n", "    grant:\n      - module: agent_spawn\n"),
			"agents[0].delegate_to[0]", "instruction",
		},
		"an agent's capabilities": {
			shortFormApp("    delegate_to: [helper]\n    capabilities:\n      default_polcy: approve\n", "    grant:\n      - module: agent_spawn\n"),
			"agents[0].capabilities", "default_polcy",
		},
		"an entry of an agent's capabilities": {
			shortFormApp("    delegate_to: [helper]\n    capabilities:\n      approve:\n        - module: filesystem\n          actions: [write]\n          mode: ask\n", "    grant:\n      - module: agent_spawn\n"),
			"agents[0].capabilities.approve[0]", "mode",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			msgs := compileMisplaced(t, tc.body)
			for _, m := range msgs {
				if strings.Contains(m, tc.path) && strings.Contains(m, `"`+tc.key+`"`) {
					return
				}
			}
			t.Fatalf("want an error on %s naming %q, got: %v", tc.path, tc.key, msgs)
		})
	}
}

func TestShortFormEntries_EveryValidFormStillCompiles(t *testing.T) {
	cases := map[string]string{
		"short and long grants": shortFormApp("    delegate_to: [helper]\n",
			"    grant:\n      - agent_spawn\n      - filesystem.read\n      - {module: filesystem, actions: [glob, grep], reason: browse}\n      - {module: filesystem, tools: [read]}\n"+
				"    approve:\n      - {module: filesystem, actions: [write], reason: writes}\n    deny:\n      - filesystem.edit\n"),
		"both delegate_to forms":               shortFormApp("    delegate_to:\n      - helper\n      - {id: helper, instructions: always}\n", "    grant:\n      - module: agent_spawn\n"),
		"an agent's capabilities as a list":    shortFormApp("    delegate_to: [helper]\n    capabilities: [writing]\n", "    grant:\n      - module: agent_spawn\n"),
		"an agent's capabilities as a mapping": shortFormApp("    delegate_to: [helper]\n    capabilities:\n      default_policy: approve\n      grant:\n        - filesystem.read\n        - {module: agent_spawn, reason: team}\n", "    grant:\n      - module: agent_spawn\n"),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if msgs := compileMisplaced(t, body); len(msgs) > 0 {
				t.Fatalf("a valid app must still compile, got: %v", msgs)
			}
		})
	}
}

func TestShortFormEntries_AFlowBranchWithAnUnknownKeyIsRefused(t *testing.T) {
	parallel := func(second string) string {
		return "    - id: step\n      type: parallel\n      branches:\n        - a\n" + second + "      routes:\n        - to: done\n" +
			"    - id: a\n      type: agent\n      agent: main\n" +
			"    - id: b\n      type: agent\n      agent: main\n" +
			"    - id: done\n      type: terminal\n"
	}
	mustReject(t, "a branch with a typo", parallel("        - {to: b, wen: later}\n"), `"wen"`)
	if msgs := compileFlow(t, parallel("        - {to: b}\n")); len(msgs) > 0 {
		t.Fatalf("a branch written {to: b} must still compile, got: %v", msgs)
	}
}
