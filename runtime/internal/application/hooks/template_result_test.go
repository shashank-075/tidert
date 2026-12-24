package hooks

import "testing"

func TestTemplateReachesAFieldOfTheToolOutput(t *testing.T) {
	p := Payload{ToolResult: map[string]any{
		"status": "completed",
		"error":  "",
		"text":   "{\n  \"stdout\": \"hello pipe demo\",\n  \"exit_code\": 0,\n  \"lines\": [\"a\", \"b\"]\n}",
	}}
	cases := map[string]string{
		"{{tool.result.stdout}}":    "hello pipe demo",
		"{{tool.result.exit_code}}": "0",
		"{{tool.result.lines.1}}":   "b",
		"{{tool.result.status}}":    "completed",
		"{{tool.result.missing}}":   "",
	}
	for in, want := range cases {
		if got := renderTemplate(in, p); got != want {
			t.Errorf("%s = %q, want %q", in, got, want)
		}
	}
}

func TestTemplateOnAPlainTextToolOutput(t *testing.T) {
	p := Payload{ToolResult: map[string]any{"status": "completed", "text": "just text"}}
	if got := renderTemplate("{{tool.result.stdout}}", p); got != "" {
		t.Errorf("got %q, want empty", got)
	}
	if got := renderTemplate("{{tool.result.text}}", p); got != "just text" {
		t.Errorf("got %q", got)
	}
}
