package compiler_test

import "testing"

func TestChannelPluginProviders(t *testing.T) {
	const plugin = "            channel: echo@1\n            conversation:\n              key: \"{{secret.KEY}}\"\n"
	for name, tc := range map[string]struct{ mode, body, want string }{
		"in a conversation app":      {"conversation", plugin + "              users: {mode: linked}\n", ""},
		"without a project key":      {"conversation", "            channel: echo@1\n", "no project key"},
		"with an unknown user mode":  {"conversation", plugin + "              users: {mode: anyone}\n", "not a users mode"},
		"with a resolver":            {"conversation", plugin + "              users: {mode: resolver, resolver: {url: \"https://example.com/r\", secret: s}}\n", ""},
		"with a resolver and no key": {"conversation", "            channel: echo@1\n            conversation:\n              users: {mode: resolver, resolver: {url: \"https://example.com/r\", secret: s}}\n", ""},
		"with turn events":           {"conversation", plugin + "              answers: last\n              events: {url: \"https://example.com/e\", secret: s, types: [turn.completed]}\n", ""},
		"with an unknown event":      {"conversation", plugin + "              events: {url: \"https://example.com/e\", secret: s, types: [turn.done]}\n", "is not one of"},
		"with unknown answers":       {"conversation", plugin + "              answers: first\n", "is not one of"},
		"with stop words":            {"conversation", plugin + "              stop_words: [stop, arrête]\n", ""},
		"with a pause for humans":    {"conversation", plugin + "              human_pause: 4h\n", ""},
		"with a bad pause":           {"conversation", plugin + "              human_pause: later\n", "is not a duration"},
		"with a bad stop word":       {"conversation", plugin + "              stop_words: [\"stop!\"]\n", "punctuation at its end"},
		"with events":                {"conversation", plugin + "              events: {url: \"https://example.com/e\", secret: s}\n", ""},
		"with events unsigned":       {"conversation", plugin + "              events: {url: \"https://example.com/e\"}\n", "need events.secret"},
		"with a resolver unsigned":   {"conversation", plugin + "              users: {mode: resolver, resolver: {url: \"https://example.com/r\"}}\n", "needs resolver.secret"},
		"with a batch":               {"conversation", plugin + "              batch: {idle: 1500ms, max: 8s}\n", ""},
		"with a bad batch":           {"conversation", plugin + "              batch: {idle: soon}\n", "not a duration"},
		"beside an adapter":          {"conversation", plugin + "            adapter: telegram\n", "keep one"},
		"in a one_shot app":          {"one_shot", plugin, "only valid in mode: background"},
		"an adapter in a conversation app is still refused": {"conversation",
			"            adapter: telegram\n            config: {token: shh}\n            activation: {agent: main}\n", "only valid in mode: background"},
	} {
		t.Run(name, func(t *testing.T) {
			msgs := compileProviderIn(t, tc.mode, tc.body)
			if tc.want == "" && len(msgs) > 0 {
				t.Fatalf("it must compile: %v", msgs)
			}
			if tc.want != "" && !hasMsg(msgs, tc.want) {
				t.Fatalf("want %q, got %v", tc.want, msgs)
			}
		})
	}
}
