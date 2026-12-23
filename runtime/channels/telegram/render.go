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
	kept      = regexp.MustCompile("\x00([0-9]+)\x00")

	escape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
)

// render writes Markdown in the HTML that Telegram reads. It has no tables: they are drawn in fixed width.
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
	s = table.ReplaceAllStringFunc(s, func(all string) string { return keep("<pre>" + escape.Replace(drawn(all)) + "</pre>") })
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
	s = quote.ReplaceAllStringFunc(s, func(all string) string {
		return "<blockquote>" + quoteMark.ReplaceAllString(all, "") + "</blockquote>"
	})
	put := func(all string) string {
		i, _ := strconv.Atoi(strings.Trim(all, "\x00"))
		return ready[i]
	}
	// Twice: an address may hold an escaped character.
	return kept.ReplaceAllStringFunc(kept.ReplaceAllStringFunc(s, put), put)
}

// drawn lines up the columns of a table.
func drawn(md string) string {
	var rows [][]string
	var widths []int
	for i, line := range strings.Split(md, "\n") {
		if i == 1 {
			continue
		}
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		for c := range cells {
			cells[c] = strings.NewReplacer("**", "", "`", "").Replace(strings.TrimSpace(cells[c]))
			if c == len(widths) {
				widths = append(widths, 0)
			}
			widths[c] = max(widths[c], utf8.RuneCountInString(cells[c]))
		}
		rows = append(rows, cells)
	}
	var out []string
	for i, cells := range rows {
		var line strings.Builder
		for c, cell := range cells {
			line.WriteString(cell + strings.Repeat(" ", widths[c]-utf8.RuneCountInString(cell)+2))
		}
		out = append(out, strings.TrimRight(line.String(), " "))
		if i == 0 {
			total := 0
			for _, w := range widths {
				total += w + 2
			}
			out = append(out, strings.Repeat("─", max(total-2, 1)))
		}
	}
	if all := strings.Join(out, "\n"); utf8.RuneCountInString(all) <= 3*utf8.RuneCountInString(md) {
		return all
	}
	// One very long cell would fill the message with spaces.
	return md
}
