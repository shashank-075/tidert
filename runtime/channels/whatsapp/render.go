package main

import (
	"regexp"
	"strings"
)

var (
	code      = regexp.MustCompile("(?s)```.*?```|`[^`\n]+`")
	fence     = regexp.MustCompile("^```[\\w+-]+\n")
	link      = regexp.MustCompile(`!?\[([^\]\n]+)\]\(([^)\s]+)\)`)
	heading   = regexp.MustCompile(`(?m)^#{1,6}[ \t]+(.+?)[ \t]*#*$`)
	bullet    = regexp.MustCompile(`(?m)^([ \t]*)\*[ \t]+`)
	strong    = regexp.MustCompile(`\*\*([^\s*](?:[^\n]*?[^\s*])?)\*\*`)
	emphasis  = regexp.MustCompile(`(^|[^\w*])\*([^\s*](?:[^*\n]*[^\s*])?)\*($|[^\w*])`)
	struck    = regexp.MustCompile(`~~([^\s~](?:[^\n]*?[^\s~])?)~~`)
	table     = regexp.MustCompile(`(?m)^[ \t]*\|.+\|[ \t]*\n[ \t]*\|[ \t]*:?-+:?[ \t]*(?:\|[ \t]*:?-+:?[ \t]*)*\|[ \t]*(?:\n[ \t]*\|.*\|[ \t]*)*$`)
	rule      = regexp.MustCompile(`(?m)^[ \t]*(?:-{3,}|\*{3,}|_{3,})[ \t]*(?:\n|\z)`)
	folded    = regexp.MustCompile(`(?is)<blockquote(?: expandable)?>\s*(.*?)\s*</blockquote>`)
	note      = regexp.MustCompile(`(?i)<footer>[ \t]*([^\s<][^\n]*?)[ \t]*</footer>`)
	loose     = regexp.MustCompile(`(?i)</?(?:blockquote(?: expandable)?|footer)>[ \t]*\n?`)
	gap       = regexp.MustCompile(`\n(?:[ \t]*\n){2,}`)
	unescaped = regexp.MustCompile("\\\\([\\\\*_~`#\\[\\](){}.!>+-])")
)

// star stands for WhatsApp's bold mark while Markdown's own stars are read.
const star = "\x00"

// render writes Markdown the way WhatsApp shows it: *bold*, _italic_, ~struck~, > quoted, and links in full. It has
// no tables: each row is one line. <blockquote>, <blockquote expandable> and <footer> are read as well. The result is never
// longer than the text, which was already cut to WhatsApp's limit.
func render(text string) string {
	var out strings.Builder
	last := 0
	for _, at := range code.FindAllStringIndex(text, -1) {
		out.WriteString(prose(text[last:at[0]]))
		out.WriteString(fence.ReplaceAllString(text[at[0]:at[1]], "```\n"))
		last = at[1]
	}
	out.WriteString(prose(text[last:]))
	return strings.TrimSpace(out.String())
}

func prose(s string) string {
	s = strings.ReplaceAll(s, star, "")
	s = table.ReplaceAllStringFunc(s, rows)
	s = rule.ReplaceAllString(s, "")
	if strings.Contains(s, "<") {
		s = folded.ReplaceAllStringFunc(s, func(all string) string {
			inside := folded.FindStringSubmatch(all)[1]
			if quoted := "> " + strings.ReplaceAll(inside, "\n", "\n> "); len(quoted) <= len(all) {
				return quoted
			}
			return inside
		})
		s = note.ReplaceAllString(s, "*$1*")
		// A long message is cut in parts: a tag may have lost its other half.
		s = loose.ReplaceAllString(s, "")
	}
	s = gap.ReplaceAllString(s, "\n\n")
	s = link.ReplaceAllStringFunc(s, func(all string) string {
		m := link.FindStringSubmatch(all)
		if m[1] == m[2] || "mailto:"+m[1] == m[2] {
			return m[1]
		}
		return m[1] + " (" + m[2] + ")"
	})
	s = heading.ReplaceAllStringFunc(s, func(all string) string {
		return star + strings.ReplaceAll(heading.FindStringSubmatch(all)[1], "**", "") + star
	})
	s = bullet.ReplaceAllString(s, "$1- ")
	s = strong.ReplaceAllString(s, star+"$1"+star)
	// Twice: two neighbours share the space between them.
	for range 2 {
		s = emphasis.ReplaceAllString(s, "${1}_${2}_${3}")
	}
	s = struck.ReplaceAllString(s, "~$1~")
	s = unescaped.ReplaceAllString(s, "$1")
	return strings.ReplaceAll(s, star, "*")
}

// rows writes a table with one line per row, the column names first and in bold.
func rows(md string) string {
	var out []string
	for i, line := range strings.Split(md, "\n") {
		if i == 1 {
			continue
		}
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		for c := range cells {
			cells[c] = strings.TrimSpace(cells[c])
		}
		row := strings.Join(cells, " | ")
		if i == 0 {
			row = "**" + strings.ReplaceAll(row, "**", "") + "**"
		}
		out = append(out, row)
	}
	if all := strings.Join(out, "\n"); len(all) <= len(md) {
		return all
	}
	return md
}
