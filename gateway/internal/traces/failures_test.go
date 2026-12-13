package traces

import "testing"

func TestCauses_AFailureIsKeyedByWhatFailedAndWhy(t *testing.T) {
	for _, c := range []struct{ name, msg, kind, step, code, message string }{
		{"tool mcp.gmail_create_draft", `tool=mcp.gmail_create_draft: {"status":"error","error":{"code":"invalid_input","message":"Write this mail in English: no thread"}}`, "tool", "mcp.gmail_create_draft", "invalid_input", "Write this mail in English"},
		{"chat claude-sonnet", "upstream_error: rate_limit — Rate limit reached. Retry later", "model", "claude-sonnet", "upstream_error: rate_limit", "Rate limit reached"},
		{"chat claude-sonnet", "upstream_error: auth", "model", "claude-sonnet", "upstream_error: auth", "upstream_error: auth"},
		{"agent turn", "the model call timed out", "agent", "agent turn", "", "the model call timed out"},
	} {
		kind, step := stepOf(c.name)
		if kind != c.kind || step != c.step || codeOf(kind, c.msg) != c.code || messageOf(kind, c.msg) != c.message {
			t.Fatalf("%s: %s %s %q %q", c.name, kind, step, codeOf(kind, c.msg), messageOf(kind, c.msg))
		}
	}
}
