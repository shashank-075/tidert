package filesystem

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

func copyCorpus(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func naiveFiles(t *testing.T, root, pattern, include string, ignoreCase bool) []string {
	t.Helper()
	if ignoreCase {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile("(?m)" + pattern)
	if err != nil {
		re = regexp.MustCompile("(?m)" + regexp.QuoteMeta(pattern))
	}
	var out []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if include != "" {
			if ok, _ := filepath.Match(include, filepath.Base(p)); !ok {
				return nil
			}
		}
		b, _ := os.ReadFile(p)
		if re.Match(b) {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(out)
	return out
}

type benchCase struct {
	pattern    string
	include    string
	ignoreCase bool
}

func TestGrepBench_EveryQueryFindsWhatANaiveScanFinds(t *testing.T) {
	src := os.Getenv("TIDE_GREP_CORPUS")
	if src == "" {
		src = filepath.Join("..", "..", "..", "..", "docs-site", "docs")
	}
	if _, err := os.Stat(src); err != nil {
		t.Skip("no corpus")
	}
	root := copyCorpus(t, src)
	m := New()
	ctx := grepCtx(root, nil, false)
	cases := []benchCase{
		{"verified", "*.md", false},
		{"verified|vérifié|verification|vérification", "*.md", false},
		{"verified users|utilisateurs vérifiés|verified user", "*.md", false},
		{"Verified users", "", false},
		{"verified users", "", true},
		{"vérifié", "", false},
		{"identify", "*.md", false},
		{"identify\\(", "*.md", false},
		{"tideChat.identify", "", false},
		{"embed.js", "", false},
		{"data-layout", "", false},
		{"user|users|utilisateur", "*.md", false},
		{"approval|approve|approuver|approbation", "*.md", false},
		{"human|reviewer|review", "*.md", false},
		{"channel|channels|canal", "*.md", false},
		{"skill|skills|permission|role|whitelist", "*.md", false},
		{"allowed_origins", "", false},
		{"workdir_mode", "", false},
		{"workdir_mode:\\s*fixed", "", false},
		{"^## ", "*.md", false},
		{"^# Put your agent", "", false},
		{"Public key|public key", "", false},
		{"PUBLIC KEY", "", false},
		{"sub", "*.md", false},
		{"exp", "*.md", true},
		{"ES256|RS256|EdDSA", "", false},
		{"mount:", "", false},
		{"\\bkey\\b", "*.md", true},
		{"hmac", "", true},
		{"connecteur|connector", "", true},
		{"Gmail|Notion|Slack", "", false},
		{"dock", "", false},
		{"(?i)stylist", "", false},
		{"[Tt]urnstile", "", false},
		{"é", "", false},
		{"data-key=\"dk_", "", false},
		{"schema_version: 1", "", false},
		{"tools\\.modules\\.filesystem", "", false},
		{"mcp_servers|mcp", "*.md", true},
		{"budget", "*.md", true},
	}
	var failures []string
	start := time.Now()
	for _, c := range cases {
		args, _ := json.Marshal(map[string]any{"pattern": c.pattern, "include": c.include, "ignore_case": c.ignoreCase, "output_mode": "files_with_matches"})
		res, err := m.grep(ctx, args)
		if err != nil {
			failures = append(failures, c.pattern+": error "+err.Error())
			continue
		}
		data, _ := res.Data.(map[string]any)
		got, _ := data["files"].([]string)
		sort.Strings(got)
		want := naiveFiles(t, root, c.pattern, c.include, c.ignoreCase)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			failures = append(failures, "  "+c.pattern+" include="+c.include+": grep "+itoaLen(got)+" files, naive "+itoaLen(want)+" files, missing e.g. "+firstMissing(want, got))
		}
	}
	t.Logf("%d queries in %s", len(cases), time.Since(start))
	if len(failures) > 0 {
		t.Fatalf("%d/%d queries disagree with a naive scan:\n%s", len(failures), len(cases), strings.Join(failures, "\n"))
	}
}

func itoaLen(s []string) string { return strings.TrimSpace(strings.Repeat(" ", 0) + fmtInt(len(s))) }

func fmtInt(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func firstMissing(want, got []string) string {
	have := map[string]bool{}
	for _, g := range got {
		have[g] = true
	}
	for _, w := range want {
		if !have[w] {
			return w
		}
	}
	for _, g := range got {
		found := false
		for _, w := range want {
			if w == g {
				found = true
			}
		}
		if !found {
			return "(extra) " + g
		}
	}
	return "-"
}

func TestGrepBench_AMountedCorpusIsSearchedLikeTheWorkdir(t *testing.T) {
	src := filepath.Join("..", "..", "..", "..", "docs-site", "docs")
	if _, err := os.Stat(src); err != nil {
		t.Skip("no corpus")
	}
	team := t.TempDir()
	_ = os.WriteFile(filepath.Join(team, "notes.md"), []byte("team notes\n"), 0o644)
	docs := copyCorpus(t, src)
	m := New()
	if err := m.Init(t.Context(), map[string]any{"workspace": team}); err != nil {
		t.Fatal(err)
	}
	ctx := mountCtx(team, docs, "docs", t.TempDir())
	for _, c := range []struct {
		path, pattern, include string
		ignoreCase             bool
	}{
		{"mount:docs", "verified|vérifié|verification|vérification", "*.md", false},
		{"mount:docs", "verified", "", false},
		{".", "verified", "*.md", false},
		{"", "verified users|utilisateurs vérifiés|verified user", "*.md", false},
		{"mount:docs/embed", "identify", "", false},
		{"mount:docs", "hmac", "", true},
	} {
		args, _ := json.Marshal(map[string]any{"path": c.path, "pattern": c.pattern, "include": c.include, "ignore_case": c.ignoreCase, "output_mode": "files_with_matches"})
		res, err := m.grep(ctx, args)
		if err != nil {
			t.Errorf("%s %q: %v", c.path, c.pattern, err)
			continue
		}
		data, _ := res.Data.(map[string]any)
		got, _ := data["files"].([]string)
		t.Logf("path=%-18q pattern=%-50q -> %d files (scanned %v) e.g. %v", c.path, c.pattern, len(got), data["scanned"], head(got, 2))
	}
}

func head(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func TestGrepBench_DumpForComparison(t *testing.T) {
	out := os.Getenv("TIDE_GREP_DUMP")
	if out == "" {
		t.Skip("set TIDE_GREP_DUMP")
	}
	src := filepath.Join("..", "..", "..", "..", "docs-site", "docs")
	team := t.TempDir()
	docs := copyCorpus(t, src)
	m := New()
	_ = m.Init(t.Context(), map[string]any{"workspace": team})
	ctx := mountCtx(team, docs, "docs", t.TempDir())
	raw, _ := os.ReadFile(os.Getenv("TIDE_GREP_QUERIES"))
	var lines []string
	for _, q := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		parts := strings.SplitN(q, "\t", 3)
		ic := parts[2] == "i"
		args, _ := json.Marshal(map[string]any{"path": "mount:docs", "pattern": parts[0], "include": parts[1], "ignore_case": ic, "output_mode": "files_with_matches"})
		start := time.Now()
		res, _ := m.grep(ctx, args)
		el := time.Since(start)
		data, _ := res.Data.(map[string]any)
		files, _ := data["files"].([]string)
		for i := range files {
			files[i] = strings.TrimPrefix(files[i], "mount:docs/")
		}
		sort.Strings(files)
		lines = append(lines, parts[0]+"\t"+fmtInt(len(files))+"\t"+fmtInt(int(el.Microseconds()))+"\t"+strings.Join(files, ","))
	}
	_ = os.WriteFile(out, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func TestGrep_SmartCaseAndAHintWhenNothingMatches(t *testing.T) {
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "guide.md"), []byte("## Verified users\nSign with HMAC.\n"), 0o644)
	m := New()
	ctx := grepCtx(root, nil, false)
	files := func(args map[string]any) ([]string, map[string]any) {
		raw, _ := json.Marshal(args)
		res, err := m.grep(ctx, raw)
		if err != nil {
			t.Fatal(err)
		}
		data := res.Data.(map[string]any)
		f, _ := data["files"].([]string)
		return f, data
	}
	if f, _ := files(map[string]any{"pattern": "verified users", "output_mode": "files_with_matches"}); len(f) != 1 {
		t.Fatal("a lowercase pattern also finds capitalised text")
	}
	if f, _ := files(map[string]any{"pattern": "Hmac", "output_mode": "files_with_matches"}); len(f) != 0 {
		t.Fatal("a pattern with a capital letter stays case-sensitive")
	}
	if f, _ := files(map[string]any{"pattern": "verified users", "ignore_case": false, "output_mode": "files_with_matches"}); len(f) != 0 {
		t.Fatal("an explicit ignore_case=false is honoured")
	}
	if f, _ := files(map[string]any{"pattern": `\bhmac\b`, "output_mode": "files_with_matches"}); len(f) != 1 {
		t.Fatal("regex escapes like \\b never count as a capital letter")
	}
	_, data := files(map[string]any{"pattern": "nothing-here", "include": "*.txt", "output_mode": "files_with_matches"})
	hint, _ := data["hint"].(string)
	if !strings.Contains(hint, "drop include") || !strings.Contains(hint, "broader pattern") {
		t.Fatalf("an empty search says what to try next: %q", hint)
	}
	if _, data := files(map[string]any{"pattern": "hmac", "output_mode": "files_with_matches"}); data["hint"] != nil {
		t.Fatal("no hint when something matched")
	}
}

func TestGrep_EveryPathFoundInAMountOpensWithRead(t *testing.T) {
	src := filepath.Join("..", "..", "..", "..", "docs-site", "docs")
	if _, err := os.Stat(src); err != nil {
		t.Skip("no corpus")
	}
	team := t.TempDir()
	docs := copyCorpus(t, src)
	m := New()
	if err := m.Init(t.Context(), map[string]any{"workspace": team}); err != nil {
		t.Fatal(err)
	}
	ctx := mountCtx(team, docs, "docs", t.TempDir())
	for _, args := range []map[string]any{
		{"path": "mount:docs", "pattern": "verified", "output_mode": "files_with_matches"},
		{"mount": "docs", "pattern": "verified", "output_mode": "files_with_matches"},
		{"pattern": "verified", "output_mode": "files_with_matches"},
	} {
		raw, _ := json.Marshal(args)
		res, err := m.grep(ctx, raw)
		if err != nil {
			t.Fatal(err)
		}
		files, _ := res.Data.(map[string]any)["files"].([]string)
		if len(files) == 0 {
			t.Fatalf("%v found nothing", args)
		}
		for _, f := range files {
			body, _, err := m.readBody(ctx, f, readParams{})
			if err != nil || !strings.Contains(strings.ToLower(body), "verified") {
				t.Fatalf("%v returned %q, which read cannot open: %v", args, f, err)
			}
		}
	}
}

func TestGlob_AMountIsListedWithReadablePaths(t *testing.T) {
	src := filepath.Join("..", "..", "..", "..", "docs-site", "docs")
	if _, err := os.Stat(src); err != nil {
		t.Skip("no corpus")
	}
	team := t.TempDir()
	docs := copyCorpus(t, src)
	m := New()
	_ = m.Init(t.Context(), map[string]any{"workspace": team})
	ctx := mountCtx(team, docs, "docs", t.TempDir())
	for _, args := range []map[string]any{
		{"pattern": "mount:docs/api/*.md"},
		{"pattern": "api/*.md", "mount": "docs"},
		{"pattern": "**/api-users.md"},
	} {
		raw, _ := json.Marshal(args)
		res, err := m.glob(ctx, raw)
		if err != nil {
			t.Errorf("%v: %v", args, err)
			continue
		}
		data := res.Data.(map[string]any)
		tree, _ := data["tree"].(string)
		if !strings.HasPrefix(tree, "mount:docs/") || !strings.Contains(tree, "api-users.md") {
			t.Errorf("%v must list the mounted file under mount:docs/: %q", args, tree)
		}
	}
}

func fmtJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestMount_EveryToolUnderstandsMountPathsAndNeverShowsTheServerPath(t *testing.T) {
	team := t.TempDir()
	docs := t.TempDir()
	_ = os.MkdirAll(filepath.Join(docs, "embed"), 0o755)
	_ = os.WriteFile(filepath.Join(docs, "embed", "users.md"), []byte("# Verified users\n"), 0o644)
	m := New()
	if err := m.Init(t.Context(), map[string]any{"workspace": team}); err != nil {
		t.Fatal(err)
	}
	ctx := mountCtx(team, docs, "docs", t.TempDir())
	call := func(fn func(context.Context, json.RawMessage) (tool.Result, error), args map[string]any) (string, error) {
		raw, _ := json.Marshal(args)
		res, err := fn(ctx, raw)
		return fmtJSON(res), err
	}
	for _, c := range []struct {
		name string
		fn   func(context.Context, json.RawMessage) (tool.Result, error)
		args map[string]any
		want string
	}{
		{"read file", m.read, map[string]any{"path": "mount:docs/embed/users.md"}, "Verified users"},
		{"read dir", m.read, map[string]any{"path": "mount:docs"}, "Directory mount:docs"},
		{"read subdir", m.read, map[string]any{"path": "mount:docs/embed"}, "users.md"},
		{"glob", m.glob, map[string]any{"pattern": "mount:docs/**/*.md"}, "mount:docs/"},
		{"grep", m.grep, map[string]any{"path": "mount:docs", "pattern": "verified", "output_mode": "files_with_matches"}, "mount:docs/embed/users.md"},
	} {
		out, err := call(c.fn, c.args)
		if err != nil || !strings.Contains(out, c.want) {
			t.Errorf("%s: want %q, got %s (err %v)", c.name, c.want, out, err)
		}
		if strings.Contains(out, docs) {
			t.Errorf("%s leaks the server path: %s", c.name, out)
		}
	}
	for _, c := range []struct {
		name string
		fn   func(context.Context, json.RawMessage) (tool.Result, error)
		args map[string]any
	}{
		{"write", m.write, map[string]any{"path": "mount:docs/new.md", "content": "x"}},
		{"edit", m.edit, map[string]any{"path": "mount:docs/embed/users.md", "old_string": "Verified", "new_string": "Hacked"}},
		{"delete", m.delete, map[string]any{"path": "mount:docs/embed/users.md"}},
	} {
		out, err := call(c.fn, c.args)
		if err == nil && !strings.Contains(strings.ToLower(out), "read-only") && !strings.Contains(strings.ToLower(out), "read only") {
			t.Errorf("%s into a read-only mount must be refused clearly, got %s", c.name, out)
		}
		if strings.Contains(out, docs) {
			t.Errorf("%s refusal leaks the server path: %s", c.name, out)
		}
	}
	b, _ := os.ReadFile(filepath.Join(docs, "embed", "users.md"))
	if string(b) != "# Verified users\n" {
		t.Fatal("the mounted file was changed")
	}
}
