package main

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	fenced    = regexp.MustCompile("(?s)```([\\w+-]*)[^\n`]*\n(.*?)\n?```")
	inline    = regexp.MustCompile("`([^`\n]+)`")
	table     = regexp.MustCompile(`(?m)^[ \t]*\|.+\|[ \t]*\n[ \t]*\|[ \t]*:?-+:?[ \t]*(?:\|[ \t]*:?-+:?[ \t]*)*\|[ \t]*(?:\n[ \t]*\|.*\|[ \t]*)*$`)
	link      = regexp.MustCompile(`!?\[([^\]\n]+)\]\(([^)\s]+)\)`)
	heading   = regexp.MustCompile(`(?m)^#{1,6}[ \t]+(.+?)[ \t]*#*$`)
	bullet    = regexp.MustCompile(`(?m)^([ \t]*)[*-][ \t]+`)
	quote     = regexp.MustCompile(`(?m)^&gt;[ \t]?.*(?:\n&gt;[ \t]?.*)*$`)
	quoteMark = regexp.MustCompile(`(?m)^&gt;[ \t]?`)
	strong    = regexp.MustCompile(`\*\*([^\s*](?:[^\n]*?[^\s*])?)\*\*`)
	starred   = regexp.MustCompile(`(^|[^\w*])\*([^\s*](?:[^*\n]*[^\s*])?)\*($|[^\w*])`)
	underline = regexp.MustCompile(`(^|[^\w_])_([^\s_](?:[^_\n]*[^\s_])?)_($|[^\w_])`)
	struck    = regexp.MustCompile(`~~([^\s~](?:[^\n]*?[^\s~])?)~~`)
	unescaped = regexp.MustCompile("\\\\([\\\\*_~`#\\[\\](){}.!|+-])")
	rule      = regexp.MustCompile(`(?m)^[ \t]*(?:-{3,}|\*{3,}|_{3,})[ \t]*(?:\n|\z)`)
	folded    = regexp.MustCompile(`(?is)&lt;blockquote( expandable)?&gt;\s*(.*?)\s*&lt;/blockquote&gt;`)
	note      = regexp.MustCompile(`(?i)&lt;footer&gt;[ \t]*([^\s][^\n]*?)[ \t]*&lt;/footer&gt;`)
	loose     = regexp.MustCompile(`(?i)&lt;/?(?:blockquote(?: expandable)?|footer)&gt;[ \t]*\n?`)
	gap       = regexp.MustCompile(`\n(?:[ \t]*\n){2,}`)
	kept      = regexp.MustCompile("\x00([0-9]+)\x00")

	escape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
)

// phone is how many fixed-width characters of a table stay on one line on a phone.
const phone = 36

// render writes Markdown in the HTML that Telegram reads. It has no tables: a narrow one is drawn in fixed width, a wide
// one is listed row by row. <blockquote>, <blockquote expandable> and <footer> are read as well.
func render(text string) string {
	// What is ready is set aside, so that nothing below reads it as Markdown.
	var ready []string
	keep := func(html string) string {
		ready = append(ready, html)
		return "\x00" + strconv.Itoa(len(ready)-1) + "\x00"
	}
	s := strings.ReplaceAll(text, "\x00", "")
	s = fenced.ReplaceAllStringFunc(s, func(all string) string {
		m := fenced.FindStringSubmatch(all)
		if m[1] == "" {
			return keep("<pre>" + escape.Replace(m[2]) + "</pre>")
		}
		return keep(`<pre><code class="language-` + m[1] + `">` + escape.Replace(m[2]) + "</code></pre>")
	})
	s = table.ReplaceAllStringFunc(s, func(all string) string {
		drawing, fits := drawn(all)
		if !fits {
			return listed(all)
		}
		return keep("<pre>" + escape.Replace(drawing) + "</pre>")
	})
	s = rule.ReplaceAllString(s, "")
	s = inline.ReplaceAllStringFunc(s, func(all string) string {
		return keep("<code>" + escape.Replace(strings.Trim(all, "`")) + "</code>")
	})
	s = unescaped.ReplaceAllStringFunc(s, func(all string) string { return keep(escape.Replace(all[1:])) })
	s = escape.Replace(s)
	s = link.ReplaceAllStringFunc(s, func(all string) string {
		m := link.FindStringSubmatch(all)
		if !strings.HasPrefix(m[2], "http://") && !strings.HasPrefix(m[2], "https://") {
			return m[1] + " (" + strings.TrimPrefix(m[2], "mailto:") + ")"
		}
		return keep(`<a href="`+strings.ReplaceAll(m[2], `"`, "%22")+`">`) + m[1] + keep("</a>")
	})
	s = heading.ReplaceAllStringFunc(s, func(all string) string {
		return "<b>" + strings.ReplaceAll(heading.FindStringSubmatch(all)[1], "**", "") + "</b>"
	})
	s = bullet.ReplaceAllString(s, "$1• ")
	s = strong.ReplaceAllString(s, "<b>$1</b>")
	// Twice: two neighbours share the space between them.
	for range 2 {
		s = starred.ReplaceAllString(s, "${1}<i>${2}</i>${3}")
		s = underline.ReplaceAllString(s, "${1}<i>${2}</i>${3}")
	}
	s = struck.ReplaceAllString(s, "<s>$1</s>")
	if strings.Contains(s, "&lt;") {
		s = folded.ReplaceAllStringFunc(s, func(all string) string {
			m := folded.FindStringSubmatch(all)
			if m[2] == "" {
				return ""
			}
			return keep("<blockquote"+strings.ToLower(m[1])+">") + quoteMark.ReplaceAllString(m[2], "") + keep("</blockquote>")
		})
		s = note.ReplaceAllString(s, "<i>$1</i>")
		// A long message is cut in parts: a tag may have lost its other half.
		s = loose.ReplaceAllString(s, "")
	}
	s = quote.ReplaceAllStringFunc(s, func(all string) string {
		return "<blockquote>" + quoteMark.ReplaceAllString(all, "") + "</blockquote>"
	})
	s = strings.TrimSpace(gap.ReplaceAllString(s, "\n\n"))
	put := func(all string) string {
		i, _ := strconv.Atoi(strings.Trim(all, "\x00"))
		return ready[i]
	}
	// Twice: an address may hold an escaped character.
	return kept.ReplaceAllStringFunc(kept.ReplaceAllStringFunc(s, put), put)
}

// cellsOf reads the rows of a table, the header first.
func cellsOf(md string) [][]string {
	var rows [][]string
	for i, line := range strings.Split(md, "\n") {
		if i == 1 {
			continue
		}
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		for c := range cells {
			cells[c] = strings.TrimSpace(cells[c])
		}
		rows = append(rows, cells)
	}
	return rows
}

// drawn lines up the columns of a table, and tells whether a phone shows a row on one line.
func drawn(md string) (string, bool) {
	rows := cellsOf(md)
	var widths []int
	for _, cells := range rows {
		for c := range cells {
			cells[c] = strings.NewReplacer("**", "", "`", "").Replace(cells[c])
			if c == len(widths) {
				widths = append(widths, 0)
			}
			widths[c] = max(widths[c], utf8.RuneCountInString(cells[c]))
		}
	}
	total := -2
	for _, w := range widths {
		total += w + 2
	}
	if total > phone {
		return "", false
	}
	var out []string
	for i, cells := range rows {
		var line strings.Builder
		for c, cell := range cells {
			line.WriteString(cell + strings.Repeat(" ", widths[c]-utf8.RuneCountInString(cell)+2))
		}
		out = append(out, strings.TrimRight(line.String(), " "))
		if i == 0 {
			out = append(out, strings.Repeat("─", max(total, 1)))
		}
	}
	return strings.Join(out, "\n"), true
}

// listed writes a table row by row, still in Markdown: the first cell in bold, then each other cell after its column's name.
func listed(md string) string {
	rows := cellsOf(md)
	var out []string
	for _, cells := range rows[1:] {
		var lines []string
		for c, cell := range cells {
			switch {
			case cell == "":
			case c == 0:
				lines = append(lines, "**"+strings.ReplaceAll(cell, "**", "")+"**")
			case c < len(rows[0]) && rows[0][c] != "":
				lines = append(lines, "- "+strings.ReplaceAll(rows[0][c], "**", "")+": "+cell)
			default:
				lines = append(lines, "- "+cell)
			}
		}
		out = append(out, strings.Join(lines, "\n"))
	}
	if all := strings.Join(out, "\n\n"); utf8.RuneCountInString(all) <= 3*utf8.RuneCountInString(md) {
		return all
	}
	// Long column names over many rows would not fit in the message.
	return md
}
