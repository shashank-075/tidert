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
	unescaped = regexp.MustCompile("\\\\([\\\\*_~`#\\[\\](){}.!>+-])")
)

// star stands for WhatsApp's bold mark while Markdown's own stars are read.
const star = "\x00"

// render writes Markdown the way WhatsApp shows it: *bold*, _italic_, ~struck~, and links in full. The result is never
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
	return out.String()
}

func prose(s string) string {
	s = strings.ReplaceAll(s, star, "")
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
