package filesystem

import (
	"fmt"
	"strings"
	"testing"
)

func TestGrep_IncludeBraceExpansion(t *testing.T) {
	m, ctx := hardenModule(t)
	m.write(ctx, mustJSON(map[string]any{"path": "src/a.ts", "content": "const useState = 1\n"}))
	m.write(ctx, mustJSON(map[string]any{"path": "src/b.tsx", "content": "const useEffect = 2\n"}))
	m.write(ctx, mustJSON(map[string]any{"path": "src/c.js", "content": "const useState = 3\n"}))

	r, err := m.grep(ctx, mustJSON(map[string]any{
		"pattern": "useState|useEffect", "include": "*.{ts,tsx}", "output_mode": "count",
	}))
	if err != nil || !r.Success {
		t.Fatalf("grep brace include: %v %v", err, r.Error)
	}
	got := fmt.Sprint(r.Data)

	if !strings.Contains(got, "2") {
		t.Fatalf("brace include *.{ts,tsx} matched wrong count (expected 2): %v", r.Data)
	}
}

func TestGrep_IncludePlainStillWorks(t *testing.T) {
	m, ctx := hardenModule(t)
	m.write(ctx, mustJSON(map[string]any{"path": "a.ts", "content": "hit here\n"}))
	m.write(ctx, mustJSON(map[string]any{"path": "a.md", "content": "hit here\n"}))
	r, _ := m.grep(ctx, mustJSON(map[string]any{"pattern": "hit", "include": "*.ts", "output_mode": "files_with_matches"}))
	got := fmt.Sprint(r.Data)
	if !strings.Contains(got, "a.ts") || strings.Contains(got, "a.md") {
		t.Fatalf("plain include *.ts broken: %v", r.Data)
	}
}

func TestExpandRange_AHugeStepNeverOverflows(t *testing.T) {
	for _, in := range []string{"a..z..-9223372036854775808", "a..z..4294967393", "1..3..-9223372036854775808"} {
		out := expandRange(in)
		if len(out) > 1 && in != "1..3..-9223372036854775808" {
			t.Fatalf("%s: %v, want at most the first letter", in, out)
		}
		for _, s := range out {
			if s != "a" && s != "1" {
				t.Fatalf("%s gave %q", in, s)
			}
		}
	}
}
