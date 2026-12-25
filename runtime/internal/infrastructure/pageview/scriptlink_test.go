package pageview

import "testing"

func TestScriptLink_EverySpellingOfAScriptSchemeIsDropped(t *testing.T) {
	for _, raw := range []string{"javascript:alert(1)", "JavaScript:alert(1)", " java\tscript:alert(1)", "vbscript:msgbox", "data:text/html,<script>x</script>"} {
		if !scriptLink(raw) {
			t.Errorf("%q is a script link", raw)
		}
	}
	for _, raw := range []string{"/docs", "https://example.com/a:b", "mailto:x@example.com", "page.html"} {
		if scriptLink(raw) {
			t.Errorf("%q is an ordinary link", raw)
		}
	}
}
