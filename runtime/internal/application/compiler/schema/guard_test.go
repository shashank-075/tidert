package schema

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestGuardPatternMatches(t *testing.T) {
	for _, c := range []struct {
		pattern, tool string
		want          bool
	}{
		{"bash.run", "bash.run", true}, {"bash.run", "bash.run2", false}, {"bash.*", "bash.run", true}, {"bash.*", "bashx.run", false},
		{"*", "a.b", true}, {"*.delete_*", "crm.delete_x", true}, {"*.delete_*", "crm.undelete", false}, {"a*b*c", "abc", true},
		{"a*b*c", "acb", false}, {"a*a", "a", false}, {"mcp_*.a/b", "mcp_x.a/b", true}, {"*.a*y", "m.a/x/y", true}, {"", "a.b", false},
		{"mcp.delete_file", "mcp_drive.delete_file", true}, {"mcp.*", "mcp_drive.list", true}, {"mcp.delete_file", "crm.delete_file", false},
	} {
		if got := GuardPatternMatches(c.pattern, c.tool); got != c.want {
			t.Errorf("%q on %q = %v, want %v", c.pattern, c.tool, got, c.want)
		}
	}
}

func TestGuardText(t *testing.T) {
	var r GuardRule
	if err := yaml.Unmarshal([]byte("message: {fr: Bonjour, en: Hello}"), &r); err != nil {
		t.Fatal(err)
	}
	for lang, want := range map[string]string{"fr": "Bonjour", "fr-FR": "Bonjour", "de": "Hello", "": "Hello"} {
		if got := r.Message.In(lang); got != want {
			t.Errorf("In(%q) = %q, want %q", lang, got, want)
		}
	}
	if err := yaml.Unmarshal([]byte("message: Hi"), &r); err != nil || r.Message.In("fr") != "Hi" {
		t.Fatalf("a plain text is every language's: %v %v", r.Message, err)
	}
	if err := yaml.Unmarshal([]byte("message: [a]"), &r); err == nil {
		t.Fatal("a list is not a message")
	}
}
