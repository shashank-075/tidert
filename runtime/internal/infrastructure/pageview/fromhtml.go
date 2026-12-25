package pageview

import (
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// RefAttr is the attribute an element carries so an action can find it again.
// Shared with the browser engines, which resolve a ref with the plain selector
// [data-dgn-ref='…'] — the same string on the daemon's browser and on a
// visitor's page, so one ref means one element everywhere.
const RefAttr = "data-dgn-ref"

// HiddenAttr and CheckedAttr carry what only a live browser knows, stamped onto
// the markup before it is handed here.
//
// CSS decides visibility, and no amount of reading the HTML will tell you that
// a class moved an element off-screen. A driving browser measures it — with
// getClientRects — and marks the result, so this parser can honour the truth
// instead of guessing from inline styles. Same for a checkbox the user ticked:
// the `checked` attribute is where it started, not where it is.
const (
	HiddenAttr  = "data-dgn-hidden"
	CheckedAttr = "data-dgn-checked"
)

// FromHTML builds a page model from parsed HTML.
//
// This is the fallback path, used when no browser is driving — a plain HTTP
// fetch, or a snapshot handed to us. When a browser IS available the model is
// built from its accessibility tree instead, because the browser computes role
// and name itself and gets the cases this cannot: shadow DOM, ARIA overriding
// the markup, names assembled from several elements.
//
// What it does NOT do is guess. Role comes from the implicit mapping the HTML
// accessibility API mappings define; name follows the accessible-name
// algorithm in its own order. Both are public specifications, which is what
// makes this behave on sites nobody has ever looked at.
func FromHTML(root *html.Node, pageURL string) Page {
	base, _ := url.Parse(pageURL)
	b := &builder{base: base, refs: map[*html.Node]string{}}
	b.walk(root, "", false)

	p := Page{URL: pageURL, Nodes: b.nodes, Title: b.title}
	return p
}

type builder struct {
	base  *url.URL
	nodes []Node
	title string
	n     int
	refs  map[*html.Node]string
	// keep maps an emitted ref back to its element, filled only when a caller
	// needs to resolve one — reading a region, never observing a page.
	keep map[string]*html.Node
}

func (b *builder) walk(n *html.Node, zone Zone, hidden bool) {
	if n.Type == html.ElementNode {
		if n.DataAtom == atom.Title && b.title == "" {
			b.title = strings.TrimSpace(textOf(n))
			return
		}
		if n.DataAtom == atom.Script || n.DataAtom == atom.Style ||
			n.DataAtom == atom.Noscript || n.DataAtom == atom.Svg {
			return
		}
		hidden = hidden || isHidden(n)
		if z := landmark(n); z != "" {
			zone = z
		}
		if !hidden {
			if node, ok := b.node(n, zone); ok {
				b.nodes = append(b.nodes, node)
			}
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.walk(c, zone, hidden)
	}
}

func (b *builder) node(n *html.Node, zone Zone) (Node, bool) {
	role, level := roleOf(n)
	if role == "" {
		return Node{}, false
	}
	name := accessibleName(n)
	if name == "" && role != RoleHeading {
		// A control nobody can name is a control nobody can ask for. Keeping it
		// would spend tokens teaching the model that the page is full of
		// anonymous boxes.
		if v := valueOf(n); v == "" {
			return Node{}, false
		}
	}
	out := Node{
		Ref:   b.ref(n),
		Role:  role,
		Name:  name,
		Value: valueOf(n),
		Level: level,
		Zone:  zone,
		State: stateOf(n),
	}
	if role == RoleLink {
		out.URL = b.href(n)
		if out.URL == "" {
			return Node{}, false
		}
	}
	if b.keep != nil {
		b.keep[out.Ref] = n
	}
	return out, true
}

// ref reuses an attribute already on the element when there is one. That is how
// a page stamped by the client keeps the same names the client will resolve
// against; only unmarked elements get a fresh counter.
func (b *builder) ref(n *html.Node) string {
	if r := attr(n, RefAttr); r != "" {
		return r
	}
	if r, ok := b.refs[n]; ok {
		return r
	}
	b.n++
	r := "e" + strconv.Itoa(b.n)
	b.refs[n] = r
	return r
}

// href resolves a link and strips the origin when it stays on the same site:
// on a page with sixty links, the origin is sixty repetitions of the same
// string, and the agent gains nothing from any of them.
func (b *builder) href(n *html.Node) string {
	raw := strings.TrimSpace(attr(n, "href"))
	if raw == "" || raw == "#" || scriptLink(raw) {
		return ""
	}
	return relative(b.base, raw)
}

func scriptLink(raw string) bool {
	scheme, _, ok := strings.Cut(strings.ToLower(strings.Join(strings.Fields(raw), "")), ":")
	return ok && (scheme == "javascript" || scheme == "vbscript" || scheme == "data")
}

// relativeTo is the same rule, for callers that hold the page URL as a string
// — the accessibility path, where the browser hands back absolute links.
func relativeTo(pageURL, raw string) string {
	if raw == "" {
		return ""
	}
	base, err := url.Parse(pageURL)
	if err != nil {
		return raw
	}
	return relative(base, raw)
}

// relative drops the origin when a link stays on the same site. On a page with
// sixty links that origin is sixty repetitions of the same string, and the
// agent learns nothing from any of them.
func relative(base *url.URL, raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if base != nil {
		u = base.ResolveReference(u)
		if u.Host == base.Host && u.Scheme == base.Scheme {
			out := u.EscapedPath()
			if u.RawQuery != "" {
				out += "?" + u.RawQuery
			}
			if u.Fragment != "" {
				out += "#" + u.Fragment
			}
			if out == "" {
				out = "/"
			}
			return out
		}
	}
	return u.String()
}

// roleOf maps an element to its ARIA role. An explicit role wins, as the
// specification says; otherwise the implicit mapping applies.
func roleOf(n *html.Node) (Role, int) {
	if r := strings.ToLower(strings.TrimSpace(attr(n, "role"))); r != "" {
		switch Role(r) {
		case RoleLink, RoleButton, RoleTextbox, RoleCombobox, RoleCheckbox,
			RoleRadio, RoleTab, RoleMenuitem, RoleOption, RoleSlider,
			RoleDialog, RoleAlert:
			return Role(r), 0
		case RoleHeading:
			lvl, _ := strconv.Atoi(attr(n, "aria-level"))
			return RoleHeading, lvl
		case "searchbox":
			return RoleTextbox, 0
		case "presentation", "none":
			return "", 0
		}
	}
	switch n.DataAtom {
	case atom.A, atom.Area:
		if attr(n, "href") == "" {
			return "", 0
		}
		return RoleLink, 0
	case atom.Button, atom.Summary:
		return RoleButton, 0
	case atom.H1:
		return RoleHeading, 1
	case atom.H2:
		return RoleHeading, 2
	case atom.H3:
		return RoleHeading, 3
	case atom.H4:
		return RoleHeading, 4
	case atom.H5:
		return RoleHeading, 5
	case atom.H6:
		return RoleHeading, 6
	case atom.Textarea:
		return RoleTextbox, 0
	case atom.Select:
		return RoleCombobox, 0
	case atom.Option:
		return RoleOption, 0
	case atom.Dialog:
		return RoleDialog, 0
	case atom.Output:
		return RoleAlert, 0
	case atom.Input:
		switch strings.ToLower(attr(n, "type")) {
		case "hidden":
			return "", 0
		case "checkbox":
			return RoleCheckbox, 0
		case "radio":
			return RoleRadio, 0
		case "range":
			return RoleSlider, 0
		case "button", "submit", "reset", "image":
			return RoleButton, 0
		default:
			return RoleTextbox, 0
		}
	}
	return "", 0
}

// accessibleName follows the accessible-name computation, in its order:
// aria-labelledby, then aria-label, then what the markup itself provides for
// this element, then title. Nine hand-written label guesses collapse into this.
func accessibleName(n *html.Node) string {
	if ids := strings.Fields(attr(n, "aria-labelledby")); len(ids) > 0 {
		if root := rootOf(n); root != nil {
			var parts []string
			for _, id := range ids {
				if t := byID(root, id); t != nil {
					if s := strings.TrimSpace(textOf(t)); s != "" {
						parts = append(parts, s)
					}
				}
			}
			if len(parts) > 0 {
				return clip(strings.Join(parts, " "))
			}
		}
	}
	if s := strings.TrimSpace(attr(n, "aria-label")); s != "" {
		return clip(s)
	}
	if s := nativeName(n); s != "" {
		return clip(s)
	}
	if s := strings.TrimSpace(attr(n, "title")); s != "" {
		return clip(s)
	}
	if s := strings.TrimSpace(attr(n, "placeholder")); s != "" {
		return clip(s)
	}
	return ""
}

// nativeName is the "host language" step: what HTML itself says names this
// element.
func nativeName(n *html.Node) string {
	switch n.DataAtom {
	case atom.Input:
		switch strings.ToLower(attr(n, "type")) {
		case "submit":
			if v := attr(n, "value"); v != "" {
				return v
			}
			return "Submit"
		case "reset":
			if v := attr(n, "value"); v != "" {
				return v
			}
			return "Reset"
		case "button":
			return attr(n, "value")
		case "image":
			return attr(n, "alt")
		}
		return labelFor(n)
	case atom.Textarea, atom.Select:
		return labelFor(n)
	case atom.Fieldset:
		return childText(n, atom.Legend)
	case atom.Table:
		return childText(n, atom.Caption)
	case atom.Img:
		return attr(n, "alt")
	}
	// Buttons, links, headings and options are named by their own contents.
	return strings.TrimSpace(textOf(n))
}

// labelFor finds the <label> that names a form control: the wrapping one, or
// the one pointing at its id.
func labelFor(n *html.Node) string {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.DataAtom == atom.Label {
			return strings.TrimSpace(textOf(p))
		}
	}
	id := attr(n, "id")
	if id == "" {
		return ""
	}
	root := rootOf(n)
	if root == nil {
		return ""
	}
	var found string
	var walk func(*html.Node)
	walk = func(c *html.Node) {
		if found != "" {
			return
		}
		if c.Type == html.ElementNode && c.DataAtom == atom.Label && attr(c, "for") == id {
			found = strings.TrimSpace(textOf(c))
			return
		}
		for k := c.FirstChild; k != nil; k = k.NextSibling {
			walk(k)
		}
	}
	walk(root)
	return found
}

func valueOf(n *html.Node) string {
	switch n.DataAtom {
	case atom.Input:
		switch strings.ToLower(attr(n, "type")) {
		case "checkbox", "radio", "submit", "reset", "button", "image", "password":
			return ""
		}
		return clip(attr(n, "value"))
	case atom.Textarea:
		return clip(strings.TrimSpace(textOf(n)))
	case atom.Select:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.DataAtom == atom.Option && hasAttr(c, "selected") {
				return clip(strings.TrimSpace(textOf(c)))
			}
		}
	}
	return ""
}

func stateOf(n *html.Node) State {
	s := State{
		Disabled: hasAttr(n, "disabled") || attr(n, "aria-disabled") == "true",
		Required: hasAttr(n, "required") || attr(n, "aria-required") == "true",
		// The live state first: `checked` is where the control started, not
		// where the user left it.
		Checked: attr(n, CheckedAttr) != "" ||
			hasAttr(n, "checked") || attr(n, "aria-checked") == "true",
	}
	if v := attr(n, "aria-invalid"); v != "" && v != "false" {
		s.Invalid = true
	}
	if v := attr(n, "aria-expanded"); v == "true" || v == "false" {
		e := v == "true"
		s.Expanded = &e
	}
	if d := attr(n, "aria-errormessage"); d != "" {
		if root := rootOf(n); root != nil {
			if t := byID(root, d); t != nil {
				s.Message = clip(strings.TrimSpace(textOf(t)))
			}
		}
	}
	return s
}

// landmark maps an element to the region of the page it opens. Landmarks are
// declared by the author, so this replaces guessing from class names.
func landmark(n *html.Node) Zone {
	switch strings.ToLower(attr(n, "role")) {
	case "navigation":
		return ZoneNav
	case "main":
		return ZoneMain
	case "complementary":
		return ZoneAside
	case "contentinfo":
		return ZoneFooter
	case "banner":
		return ZoneNav
	case "dialog", "alertdialog":
		return ZoneDialog
	}
	switch n.DataAtom {
	case atom.Nav, atom.Header:
		return ZoneNav
	case atom.Main:
		return ZoneMain
	case atom.Aside:
		return ZoneAside
	case atom.Footer:
		return ZoneFooter
	case atom.Dialog:
		if hasAttr(n, "open") {
			return ZoneDialog
		}
	}
	return ""
}

func isHidden(n *html.Node) bool {
	// Measured by a real browser, when one was involved: it beats every guess
	// this function could make from the markup.
	if attr(n, HiddenAttr) != "" {
		return true
	}
	if hasAttr(n, "hidden") || attr(n, "aria-hidden") == "true" {
		return true
	}
	st := strings.ToLower(attr(n, "style"))
	return strings.Contains(st, "display:none") || strings.Contains(st, "display: none") ||
		strings.Contains(st, "visibility:hidden") || strings.Contains(st, "visibility: hidden")
}

// ── small helpers ────────────────────────────────────────────────────────────

const maxName = 140

func clip(s string) string {
	// Zero-width characters are not whitespace to Fields, so they survived into
	// names and made two identical labels compare unequal.
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\u200b', '\u200c', '\u200d', '\ufeff':
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxName {
		return s
	}
	return s[:maxName-1] + "…"
}

func parseURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	return u
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func textOf(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(c *html.Node) {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
			return
		}
		if c.Type == html.ElementNode &&
			(c.DataAtom == atom.Script || c.DataAtom == atom.Style) {
			return
		}
		// A separator between block-level children, or their text runs together:
		// "Previous" + "Tutorial" read as one word "PreviousTutorial".
		if c.Type == html.ElementNode && isBlock(c.DataAtom) && b.Len() > 0 {
			b.WriteByte(' ')
		}
		for k := c.FirstChild; k != nil; k = k.NextSibling {
			walk(k)
		}
	}
	walk(n)
	return b.String()
}

func isBlock(a atom.Atom) bool {
	switch a {
	case atom.Div, atom.P, atom.Li, atom.Tr, atom.Td, atom.Th, atom.Section,
		atom.Article, atom.Header, atom.Footer, atom.Nav, atom.Aside, atom.Main,
		atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6, atom.Br:
		return true
	}
	return false
}

func childText(n *html.Node, a atom.Atom) string {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.DataAtom == a {
			return strings.TrimSpace(textOf(c))
		}
	}
	return ""
}

func rootOf(n *html.Node) *html.Node {
	for n != nil && n.Parent != nil {
		n = n.Parent
	}
	return n
}

func byID(root *html.Node, id string) *html.Node {
	var found *html.Node
	var walk func(*html.Node)
	walk = func(c *html.Node) {
		if found != nil {
			return
		}
		if c.Type == html.ElementNode && attr(c, "id") == id {
			found = c
			return
		}
		for k := c.FirstChild; k != nil; k = k.NextSibling {
			walk(k)
		}
	}
	walk(root)
	return found
}
