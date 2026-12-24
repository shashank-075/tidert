package ctxinject

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness/schema"
)

type Data struct {
	User    map[string]any
	App     map[string]any
	Agent   map[string]any
	Session map[string]any
	Env     map[string]any
	// Client: context the HOST APP that embeds this agent provided about the
	// current visitor and page (self-declared by the site, per turn). Empty for
	// every non-embed session, so it costs nothing there.
	Client map[string]any
	// Account: a published app's user as the server knows them (verified),
	// nil for everyone else.
	Account map[string]any
	// Task: the task-manager context for a task-bound session (nil otherwise).
	Task    map[string]any
	Company map[string]any
	Now     time.Time
}

func (d Data) bag() map[string]any {
	b := map[string]any{
		"user":    d.User,
		"app":     d.App,
		"agent":   d.Agent,
		"session": d.Session,
		"env":     d.Env,
		"client":  d.Client,
		"task":    d.Task,
		"company": d.Company,
	}
	if !d.Now.IsZero() {
		b["date"] = d.Now.Format("2006-01-02")
		b["time"] = d.Now.Format("15:04")
		b["datetime"] = d.Now.Format("2006-01-02 15:04")
		b["weekday"] = d.Now.Weekday().String()
	}
	return b
}

var placeholder = regexp.MustCompile(`\{\{\s*([\w.]+)\s*\}\}`)

func Merge(app, agent *schema.ContextBlock) []schema.ContextSection {
	var out []schema.ContextSection
	idx := map[string]int{}
	add := func(s schema.ContextSection) {
		if s.ID != "" {
			if i, ok := idx[s.ID]; ok {
				out[i] = s
				return
			}
			idx[s.ID] = len(out)
		}
		out = append(out, s)
	}
	if app != nil {
		for _, s := range app.Sections {
			add(s)
		}
	}
	if agent != nil {
		for _, s := range agent.Sections {
			add(s)
		}
	}
	return out
}

// turnBuiltins change from one message of the user to the next.
var turnBuiltins = map[string]bool{
	"datetime": true, "date": true, "session": true, "client_context": true, "attachments": true,
	"task_context": true, "project_context": true,
}

// turnVars are the placeholders whose value changes from one message of the user to the next.
var turnVars = map[string]bool{
	"date": true, "time": true, "datetime": true, "weekday": true, "session": true, "client": true, "task": true,
}

func changesEachTurn(s schema.ContextSection) bool {
	if b := strings.TrimSpace(s.Builtin); b != "" {
		return turnBuiltins[strings.ToLower(b)]
	}
	for _, m := range placeholder.FindAllStringSubmatch(s.Template, -1) {
		if head, _, _ := strings.Cut(m[1], "."); turnVars[head] && m[1] != "session.workdir" {
			return true
		}
	}
	return false
}

// Split separates the sections that stay the same through a conversation from those that change at each message. The
// first belong in the system prompt. The others go next to the message they describe: ahead of the conversation, each
// change would make the provider read the whole conversation again instead of taking it from its cache.
func Split(sections []schema.ContextSection) (stable, turn []schema.ContextSection) {
	for _, s := range sections {
		if changesEachTurn(s) {
			turn = append(turn, s)
		} else {
			stable = append(stable, s)
		}
	}
	return stable, turn
}

func Render(sections []schema.ContextSection, d Data) string {
	if len(sections) == 0 {
		return ""
	}
	bag := d.bag()
	type block struct {
		prio, idx int
		text      string
	}
	var blocks []block
	for i, s := range sections {
		if w := strings.TrimSpace(s.When); w != "" && !evalWhen(bag, w) {
			continue
		}
		body := strings.TrimRight(sectionBody(s, d, bag), "\n")
		if strings.TrimSpace(body) == "" {
			continue
		}
		text := body
		if t := strings.TrimSpace(s.Title); t != "" {
			text = "# " + t + "\n" + body
		}
		if isExternalSection(s) {
			text = "<system-reminder>\n" + text + "\n</system-reminder>"
		}
		if s.Writable {
			text += "\n\n" + writableDirective(s)
		}
		blocks = append(blocks, block{s.Priority, i, text})
	}
	sort.SliceStable(blocks, func(a, b int) bool {
		if blocks[a].prio != blocks[b].prio {
			return blocks[a].prio < blocks[b].prio
		}
		return blocks[a].idx < blocks[b].idx
	})
	parts := make([]string, len(blocks))
	for i, bl := range blocks {
		parts[i] = bl.text
	}
	return strings.Join(parts, "\n\n")
}

func writableDirective(s schema.ContextSection) string {
	target := strings.TrimSpace(s.Dir)
	if target == "" {
		target = strings.TrimSpace(s.File)
	}
	if target == "" && len(s.Files) > 0 {
		target = filepath.Dir(strings.TrimSpace(s.Files[0]))
	}
	return fileMemoryDirectiveFor(target)
}

func isExternalSection(s schema.ContextSection) bool {
	return s.File != "" || len(s.Files) > 0 || s.Dir != ""
}

func sectionBody(s schema.ContextSection, d Data, bag map[string]any) string {
	if b := strings.TrimSpace(s.Builtin); b != "" {
		if fn, ok := builtins[strings.ToLower(b)]; ok {
			return fn(d)
		}
		return ""
	}
	workdir := toString(d.Session["workdir"])
	if paths := sectionFiles(s, bag); len(paths) > 0 {
		return renderFiles(paths, s.Optional, workdir)
	}
	if dir := strings.TrimSpace(interp(s.Dir, bag)); dir != "" {
		absDir := dir
		if !filepath.IsAbs(absDir) && workdir != "" {
			absDir = filepath.Join(workdir, absDir)
		}
		if strings.Contains(strings.ToLower(filepath.Base(absDir)), "memory") {
			return renderDirBudget(absDir)
		}
		return renderDir(dir, s.Optional, workdir)
	}
	if s.Template != "" {
		return interp(s.Template, bag)
	}
	return s.Text
}

const maxFileBytes = 100 * 1024

func sectionFiles(s schema.ContextSection, bag map[string]any) []string {
	var out []string
	if f := strings.TrimSpace(interp(s.File, bag)); f != "" {
		out = append(out, f)
	}
	for _, f := range s.Files {
		if f = strings.TrimSpace(interp(f, bag)); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func renderFiles(paths []string, optional bool, workdir string) string {
	multi := len(paths) > 1
	var parts []string
	for _, p := range paths {
		content, err := readFile(p, workdir)
		if err != nil {
			if !optional {
				parts = append(parts, "[file: "+p+" — "+err.Error()+"]")
			}
			continue
		}
		if multi {
			content = "## " + filepath.Base(p) + "\n" + content
		}
		parts = append(parts, content)
	}
	return strings.Join(parts, "\n\n")
}

const memoryDirBudget = 4000

func typePriority(name string) int {
	switch {
	case strings.HasPrefix(name, "feedback_"):
		return 0
	case strings.HasPrefix(name, "project_"):
		return 1
	case strings.HasPrefix(name, "user_"):
		return 2
	case strings.HasPrefix(name, "reference_"):
		return 3
	default:
		return 4
	}
}

func renderDirBudget(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}

	type fileInfo struct {
		name    string
		modTime time.Time
		size    int64
		isIndex bool
	}

	var files []fileInfo
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, fileInfo{
			name:    e.Name(),
			modTime: info.ModTime(),
			size:    info.Size(),
			isIndex: strings.EqualFold(e.Name(), "MEMORY.md"),
		})
	}
	if len(files) == 0 {
		return ""
	}

	sort.SliceStable(files, func(i, j int) bool {
		if files[i].isIndex != files[j].isIndex {
			return files[i].isIndex
		}
		pi, pj := typePriority(files[i].name), typePriority(files[j].name)
		if pi != pj {
			return pi < pj
		}
		return files[i].modTime.After(files[j].modTime)
	})

	budget := memoryDirBudget
	var parts []string
	skipped := 0

	for _, fi := range files {
		if budget <= 0 {
			skipped++
			continue
		}
		content, err := os.ReadFile(filepath.Join(dir, fi.name))
		if err != nil {
			continue
		}
		text := string(content)
		if len(text) > budget && !fi.isIndex {
			skipped++
			continue
		}
		if len(text) > budget {
			text = text[:budget]
			if i := strings.LastIndexByte(text, '\n'); i > 0 {
				text = text[:i]
			}
			text += "\n[… truncated]"
		}
		header := "## " + fi.name
		entry := header + "\n" + text
		parts = append(parts, entry)
		budget -= len(entry)
	}

	if skipped > 0 {
		parts = append(parts, fmt.Sprintf("[%d memory file(s) not injected — budget exhausted. Use filesystem.read to load them.]", skipped))
	}
	return strings.Join(parts, "\n\n")
}

func renderDir(dir string, optional bool, workdir string) string {
	if !filepath.IsAbs(dir) && workdir != "" {
		dir = filepath.Join(workdir, dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if optional {
			return ""
		}
		return "[dir: " + dir + " — " + err.Error() + "]"
	}
	var index, rest []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		if strings.EqualFold(e.Name(), "MEMORY.md") {
			index = append(index, e.Name())
		} else {
			rest = append(rest, e.Name())
		}
	}
	sort.Strings(rest)
	paths := append(index, rest...)
	if len(paths) == 0 {
		return ""
	}
	return renderFiles(paths, optional, dir)
}

func readFile(path, workdir string) (string, error) {
	if !filepath.IsAbs(path) && workdir != "" {
		path = filepath.Join(workdir, path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if len(b) > maxFileBytes {
		s := string(b[:maxFileBytes])
		if i := strings.LastIndexByte(s, '\n'); i > 0 {
			s = s[:i]
		}
		return s + "\n[… truncated]", nil
	}
	return string(b), nil
}

func ExpandNamespaces(text string, d Data, namespaces ...string) string {
	if !strings.Contains(text, "{{") {
		return text
	}
	x := expander{bag: d.bag(), allowed: namespaces}
	if strings.Contains(text, "{{#if") {
		text = x.blocks(text)
	}
	return x.vars(text)
}

type expander struct {
	bag     map[string]any
	allowed []string
}

func (x expander) ours(path string) bool {
	head, _, _ := strings.Cut(path, ".")
	for _, n := range x.allowed {
		if n == head {
			return true
		}
	}
	return false
}

func (x expander) value(path string) string {
	v, _ := resolve(x.bag, path)
	return strings.TrimSpace(toString(v))
}

func validPath(p string) bool {
	if p == "" {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if !(c == '.' || c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func parseVar(token string) (path, def string, hasDef, ok bool) {
	path, rest, piped := strings.Cut(token, "|")
	path = strings.TrimSpace(path)
	if !validPath(path) {
		return "", "", false, false
	}
	if !piped {
		return path, "", false, true
	}
	rest = strings.TrimSpace(rest)
	arg, isDefault := strings.CutPrefix(rest, "default")
	arg = strings.TrimSpace(arg)
	if !isDefault || len(arg) < 2 || arg[0] != '"' || arg[len(arg)-1] != '"' {
		return "", "", false, false
	}
	return path, arg[1 : len(arg)-1], true, true
}

func (x expander) vars(text string) string {
	out := make([]byte, 0, len(text))
	i := 0
	for {
		j := strings.Index(text[i:], "{{")
		if j < 0 {
			break
		}
		start := i + j
		k := strings.Index(text[start+2:], "}}")
		if k < 0 {
			break
		}
		end := start + 2 + k + 2
		path, def, hasDef, ok := parseVar(text[start+2 : end-2])
		if !ok || !x.ours(path) {
			out = append(out, text[i:end]...)
			i = end
			continue
		}
		out = append(out, text[i:start]...)
		if v := x.value(path); v != "" {
			out = append(out, v...)
			i = end
			continue
		}
		if hasDef {
			out = append(out, def...)
			i = end
			continue
		}
		if nl := lastNewline(out); nl >= 0 {
			out = out[:nl+1]
		} else {
			out = out[:0]
		}
		if n := strings.IndexByte(text[end:], '\n'); n >= 0 {
			i = end + n + 1
		} else {
			i = len(text)
			if len(out) > 0 && out[len(out)-1] == '\n' {
				out = out[:len(out)-1]
			}
		}
	}
	out = append(out, text[i:]...)
	return string(out)
}

func lastNewline(b []byte) int {
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] == '\n' {
			return i
		}
	}
	return -1
}

func (x expander) blocks(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	i := 0
	for {
		j := strings.Index(text[i:], "{{#if")
		if j < 0 {
			break
		}
		start := i + j
		k := strings.Index(text[start:], "}}")
		if k < 0 {
			break
		}
		path := strings.TrimSpace(strings.TrimPrefix(text[start+2:start+k], "#if"))
		closeAt := strings.Index(text[start+k+2:], "{{/if}}")
		if closeAt < 0 || !validPath(path) || !x.ours(path) {
			b.WriteString(text[i : start+k+2])
			i = start + k + 2
			continue
		}
		inner := text[start+k+2 : start+k+2+closeAt]
		end := start + k + 2 + closeAt + len("{{/if}}")
		yes, no, _ := strings.Cut(inner, "{{else}}")
		body := no
		if x.value(path) != "" {
			body = yes
		}
		atLineStart := start == 0 || text[start-1] == '\n'
		if end < len(text) && text[end] == '\n' {
			if body != "" || !atLineStart {
				body += "\n"
			}
			end++
		}
		b.WriteString(text[i:start])
		b.WriteString(body)
		i = end
	}
	b.WriteString(text[i:])
	return b.String()
}

func interp(tmpl string, bag map[string]any) string {
	return placeholder.ReplaceAllStringFunc(tmpl, func(m string) string {
		v, _ := resolve(bag, placeholder.FindStringSubmatch(m)[1])
		return toString(v)
	})
}

func resolve(bag map[string]any, path string) (any, bool) {
	var cur any = bag
	for _, p := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		v, ok := m[p]
		if !ok {
			return nil, false
		}
		cur = v
	}
	return cur, true
}

func toString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []string:
		return strings.Join(x, ", ")
	case []any:
		parts := make([]string, 0, len(x))
		for _, e := range x {
			parts = append(parts, toString(e))
		}
		return strings.Join(parts, ", ")
	default:
		return fmt.Sprint(x)
	}
}

func evalWhen(bag map[string]any, expr string) bool {
	for _, op := range []string{">=", "<=", "!=", ">", "<", "=="} {
		i := strings.Index(expr, op)
		if i <= 0 {
			continue
		}
		path := strings.TrimSpace(expr[:i])
		rhs := strings.TrimSpace(expr[i+len(op):])
		val, ok := resolve(bag, path)
		if !ok {
			return false
		}
		return compareValues(toString(val), op, rhs)
	}
	return truthy(resolve(bag, expr))
}

func compareValues(lhs, op, rhs string) bool {
	lf, lerr := strconv.ParseFloat(lhs, 64)
	rf, rerr := strconv.ParseFloat(rhs, 64)
	if lerr == nil && rerr == nil {
		switch op {
		case ">":
			return lf > rf
		case ">=":
			return lf >= rf
		case "<":
			return lf < rf
		case "<=":
			return lf <= rf
		case "==":
			return lf == rf
		case "!=":
			return lf != rf
		}
	}
	switch op {
	case "==":
		return lhs == rhs
	case "!=":
		return lhs != rhs
	case ">":
		return lhs > rhs
	case ">=":
		return lhs >= rhs
	case "<":
		return lhs < rhs
	case "<=":
		return lhs <= rhs
	}
	return false
}

func truthy(v any, ok bool) bool {
	if !ok || v == nil {
		return false
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) != ""
	case bool:
		return x
	case []string:
		return len(x) > 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	default:
		return true
	}
}
