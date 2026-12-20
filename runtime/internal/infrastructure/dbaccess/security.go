package dbaccess

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/tidert/tidert/runtime/internal/platform/safehttp"
)

var readLeading = map[string]bool{
	"select": true, "with": true, "show": true, "explain": true,
	"describe": true, "desc": true, "table": true, "values": true,
}

var writeVerbs = []string{
	"insert", "update", "delete", "drop", "truncate", "alter", "create",
	"grant", "revoke", "replace", "merge", "call", "do", "copy", "vacuum",
	"reindex", "lock", "attach", "comment", "set", "load", "handler",
	"import", "rename", "execute", "prepare",
}

func guardStatement(query string, pol SecurityPolicy) error {
	stripped := stripSQL(query)
	stmts := splitStatements(stripped)
	if len(stmts) == 0 {
		return fmt.Errorf("empty query")
	}
	if len(stmts) > 1 {
		return fmt.Errorf("multiple statements are not allowed")
	}
	tokens := tokenize(strings.ToLower(stmts[0]))
	if len(tokens) == 0 {
		return fmt.Errorf("empty query")
	}

	denied := map[string]bool{}
	for _, d := range pol.DeniedStatements {
		denied[strings.ToLower(strings.TrimSpace(d))] = true
	}
	if pol.readOnly() {
		for _, v := range writeVerbs {
			denied[v] = true
		}
		if !readLeading[tokens[0]] {
			return fmt.Errorf("read_only: statement must start with SELECT/WITH/SHOW/EXPLAIN (got %q)", tokens[0])
		}
	}
	for _, t := range tokens {
		if denied[t] {
			return fmt.Errorf("statement contains a forbidden keyword: %q", t)
		}
	}
	if err := guardTableAccess(query, pol); err != nil {
		return err
	}
	return nil
}

// "table" is included so Postgres's bare TABLE name shorthand (equivalent to
// SELECT * FROM name, and valid under read_only's leading-keyword check) is
// covered - without it, TABLE secret_payroll bypassed AllowedTables entirely
// since it contains no from/join/into/update keyword. It also happens to
// extend the same check to CREATE/ALTER/DROP TABLE name, which is correct.
// The optional "only\s+" skips Postgres's ONLY-inheritance modifier (FROM
// ONLY parent) - without it "only" itself gets captured as the table name,
// rejecting a legitimate query against an allowed table.
var tableRefRe = regexp.MustCompile(`(?i)\b(?:from|join|into|update|table)\s+(?:only\s+)?` +
	`((?:"[^"]*"|` + "`[^`]*`" + `|[a-zA-Z_][a-zA-Z0-9_]*)` +
	`(?:\s*\.\s*(?:"[^"]*"|` + "`[^`]*`" + `|[a-zA-Z_][a-zA-Z0-9_]*))*)`)

// The optional "recursive\s+" skips WITH RECURSIVE's modifier - without it
// "recursive" itself gets captured as the CTE name, so the real alias is
// never registered as implicitly allowed and a legitimate recursive CTE
// built entirely from allowed tables gets rejected.
var cteDefRe = regexp.MustCompile(`(?i)(?:\bwith\s+(?:recursive\s+)?|,\s*)([a-zA-Z_][a-zA-Z0-9_]*)\s+as\s*\(`)

// guardTableAccess enforces SecurityPolicy.AllowedTables. Empty/nil means no
// restriction (matches every other policy field's "unset = unrestricted"
// convention in this package). CTE names declared via WITH ... AS (...) are
// query-local, not real tables, and are treated as implicitly allowed so a
// legitimate query built entirely from allowed tables never gets rejected
// just because its own CTE alias isn't itself in the list.
var commaJoinFromRe = regexp.MustCompile(`(?i)\bfrom\s+([^;()]+?)(?:\bwhere\b|\bgroup\b|\border\b|\blimit\b|\bhaving\b|\bunion\b|\bintersect\b|\bexcept\b|\bjoin\b|\bleft\b|\bright\b|\binner\b|\bfull\b|\bcross\b|$)`)

var leadingTableTokenRe = regexp.MustCompile(`^\s*(?:only\s+)?((?:"[^"]*"|` + "`[^`]*`" + `|[a-zA-Z_][a-zA-Z0-9_]*)(?:\s*\.\s*(?:"[^"]*"|` + "`[^`]*`" + `|[a-zA-Z_][a-zA-Z0-9_]*))*)`)

func guardTableAccess(query string, pol SecurityPolicy) error {
	if len(pol.AllowedTables) == 0 {
		return nil
	}
	clean := stripCommentsAndStringLiterals(query)
	allowed := make(map[string]bool, len(pol.AllowedTables))
	for _, t := range pol.AllowedTables {
		allowed[normalizeTableName(t)] = true
	}
	for _, m := range cteDefRe.FindAllStringSubmatch(clean, -1) {
		allowed[normalizeTableName(m[1])] = true
	}
	for _, m := range tableRefRe.FindAllStringSubmatch(clean, -1) {
		ref := normalizeTableName(m[1])
		if !allowed[ref] {
			return fmt.Errorf("table %q is not in allowed_tables", ref)
		}
	}
	for _, fm := range commaJoinFromRe.FindAllStringSubmatch(clean, -1) {
		parts := strings.Split(fm[1], ",")
		if len(parts) <= 1 {
			continue
		}
		for _, item := range parts[1:] {
			if tm := leadingTableTokenRe.FindStringSubmatch(item); tm != nil {
				ref := normalizeTableName(tm[1])
				if ref != "" && !allowed[ref] {
					return fmt.Errorf("table %q is not in allowed_tables", ref)
				}
			}
		}
	}
	return nil
}

// allowedName reports whether name is permitted by an AllowedTables list -
// shared by every backend's own restriction check (SQL's guardTableAccess,
// Mongo's collection check). Empty/nil means unrestricted, matching every
// other policy field's convention in this package.
func allowedName(allowed []string, name string) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, a := range allowed {
		if strings.EqualFold(a, name) {
			return true
		}
	}
	return false
}

func normalizeTableName(s string) string {
	parts := strings.Split(s, ".")
	last := strings.TrimSpace(parts[len(parts)-1])
	last = strings.Trim(last, `"`+"`")
	return strings.ToLower(last)
}

// stripCommentsAndStringLiterals is stripSQL's identifier-safe sibling: it
// blanks comments and single-quoted string literals (real SQL string
// literals) but leaves double-quoted / backtick-quoted text alone, since
// those are identifier quoting (a table literally named "My Table") that
// guardTableAccess must still be able to read.
func stripCommentsAndStringLiterals(q string) string {
	var b strings.Builder
	rs := []rune(q)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '-' && i+1 < len(rs) && rs[i+1] == '-':
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			b.WriteByte(' ')
		case c == '/' && i+1 < len(rs) && rs[i+1] == '*':
			i += 2
			for i+1 < len(rs) && !(rs[i] == '*' && rs[i+1] == '/') {
				i++
			}
			i++
			b.WriteByte(' ')
		case c == '\'':
			i++
			for i < len(rs) {
				if rs[i] == '\'' {
					if i+1 < len(rs) && rs[i+1] == '\'' {
						i += 2
						continue
					}
					break
				}
				i++
			}
			b.WriteByte(' ')
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

func stripSQL(q string) string {
	var b strings.Builder
	rs := []rune(q)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '-' && i+1 < len(rs) && rs[i+1] == '-':
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			b.WriteByte(' ')
		case c == '/' && i+1 < len(rs) && rs[i+1] == '*':
			i += 2
			for i+1 < len(rs) && !(rs[i] == '*' && rs[i+1] == '/') {
				i++
			}
			i++
			b.WriteByte(' ')
		case c == '\'' || c == '"' || c == '`':
			q := c
			i++
			for i < len(rs) {
				if rs[i] == q {
					if i+1 < len(rs) && rs[i+1] == q {
						i += 2
						continue
					}
					break
				}
				i++
			}
			b.WriteByte(' ')
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

func splitStatements(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ";") {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return out
}

var tokenRe = regexp.MustCompile(`[a-zA-Z_][a-zA-Z0-9_]*`)

func tokenize(s string) []string { return tokenRe.FindAllString(s, -1) }

func guardEgress(kind, dsn string, pol SecurityPolicy) error {
	if pol.Egress != "guarded" && !safehttp.EgressGuarded() {
		return nil
	}
	host := hostFromDSN(kind, dsn)
	if host == "" {
		return fmt.Errorf("egress blocked: missing database host")
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return fmt.Errorf("egress blocked: resolve %s: %w", host, err)
	}
	for _, ip := range ips {
		if dbBlockedIP(ip) {
			return fmt.Errorf("egress blocked: %s resolves to forbidden address %s", host, ip)
		}
	}
	return nil
}

func dbBlockedIP(ip net.IP) bool {
	return safehttp.BlockedIP(ip)
}

var mysqlTCPRe = regexp.MustCompile(`@tcp\(([^:)]+)`)

var pgKeywordHostRe = regexp.MustCompile(`(?:^|\s)(?:host|hostaddr)=(?:'([^']*)'|(\S+))`)

func hostFromDSN(kind, dsn string) string {
	if strings.Contains(dsn, "://") {
		if u, err := url.Parse(dsn); err == nil {
			return u.Hostname()
		}
	}
	switch normalizeKind(kind) {
	case "mysql":
		if m := mysqlTCPRe.FindStringSubmatch(dsn); m != nil {
			return m[1]
		}
	case "postgres":
		if m := pgKeywordHostRe.FindStringSubmatch(dsn); m != nil {
			if m[1] != "" {
				return m[1]
			}
			return m[2]
		}
	}
	return ""
}
