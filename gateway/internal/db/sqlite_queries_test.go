package db

import (
	"context"
	"database/sql"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type sourceQuery struct {
	pos string
	sql string
}

func gatewayQueries(t *testing.T) []sourceQuery {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	var out []sourceQuery
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == "tools" || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		consts := map[string]string{}
		ast.Inspect(f, func(n ast.Node) bool {
			if vs, ok := n.(*ast.ValueSpec); ok {
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						if s, ok := literal(vs.Values[i], consts); ok {
							consts[name.Name] = s
						}
					}
				}
			}
			return true
		})
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			switch sel.Sel.Name {
			case "Query", "QueryRow", "Exec":
			default:
				return true
			}
			s, ok := literal(call.Args[1], consts)
			if !ok || !looksLikeSQL(s) {
				return true
			}
			p := fset.Position(call.Pos())
			rel, _ := filepath.Rel(root, p.Filename)
			out = append(out, sourceQuery{pos: fmt.Sprintf("%s:%d", rel, p.Line), sql: s})
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func literal(e ast.Expr, consts map[string]string) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(x.Value)
		return s, err == nil
	case *ast.Ident:
		s, ok := consts[x.Name]
		return s, ok
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", false
		}
		l, ok1 := literal(x.X, consts)
		r, ok2 := literal(x.Y, consts)
		return l + r, ok1 && ok2
	case *ast.ParenExpr:
		return literal(x.X, consts)
	}
	return "", false
}

func looksLikeSQL(s string) bool {
	w := strings.ToUpper(firstWord(s))
	switch w {
	case "SELECT", "INSERT", "UPDATE", "DELETE", "WITH":
		return true
	}
	return false
}

func liteSchemaDB(t *testing.T) *sql.DB {
	t.Helper()
	dir := t.TempDir()
	p, err := New(context.Background(), "sqlite:"+filepath.Join(dir, "gw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	if err := ApplyEmbeddedMigrations(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	return p.lite.db
}

var postgresOnly = map[string]string{
	"internal/background/partitions.go": "monthly usage partitions exist only on Postgres; the keeper does not start on SQLite",
	"internal/background/retention.go":  "cleans the identity service's audit tables, only when its database is shared",
	"internal/db/accounts_repo.go":      "reads the identity service's users table, only when its database is shared",
	"internal/db/pool.go":               "probes a Postgres catalog while opening a Postgres pool",
	"internal/traces/keeper.go":         "daily trace partitions exist only on Postgres; on SQLite the keeper only deletes expired rows",
}

func TestSQLite_EveryGatewayQueryCompilesOnTheSQLiteSchema(t *testing.T) {
	conn := liteSchemaDB(t)
	queries := gatewayQueries(t)
	if len(queries) < 100 {
		t.Fatalf("found only %d queries in the source, the scan is broken", len(queries))
	}
	var failures []string
	for _, q := range queries {
		if _, ok := postgresOnly[q.pos[:strings.LastIndex(q.pos, ":")]]; ok {
			continue
		}
		st := translate(q.sql)
		if st.err != nil {
			failures = append(failures, q.pos+": "+st.err.Error())
			continue
		}
		if st.sql == "" {
			continue
		}
		if err := explain(conn, st); err != nil {
			failures = append(failures, q.pos+": "+err.Error()+"\n      "+oneLine(st.sql))
		}
	}
	sort.Strings(failures)
	if out := os.Getenv("SQLITE_QUERY_REPORT"); out != "" {
		_ = os.WriteFile(out, []byte(strings.Join(failures, "\n")+"\n"), 0o644)
	}
	if len(failures) > 0 {
		t.Fatalf("%d of %d queries do not compile on SQLite:\n%s", len(failures), len(queries), strings.Join(failures, "\n"))
	}
	t.Logf("%d queries compile on SQLite", len(queries))
}

func explain(conn *sql.DB, st liteStatement) error {
	args := make([]any, len(st.order))
	rows, err := conn.Query("EXPLAIN "+st.sql, args...)
	if err != nil {
		return err
	}
	return rows.Close()
}

func TestSQLite_TheCompileCheckRejectsABrokenQuery(t *testing.T) {
	conn := liteSchemaDB(t)
	for _, q := range []string{"SELECT nope FROM gateway_models", "SELEC 1"} {
		if explain(conn, translate(q)) == nil {
			t.Fatalf("%q must not compile", q)
		}
	}
}

func TestSQLiteMigrations_AGatewayRestartsOnItsOwnDatabase(t *testing.T) {
	path := "sqlite:" + filepath.Join(t.TempDir(), "gw.db")
	for start := 1; start <= 3; start++ {
		p, err := New(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		if err := ApplyEmbeddedMigrations(context.Background(), p); err != nil {
			p.Close()
			t.Fatalf("start %d: %v", start, err)
		}
		p.Close()
	}
	db := liteSchemaDB(t)
	for _, c := range []struct{ table, column string }{{"gateway_trace_spans", "user_id"}, {"gateway_trace_spans", "events"}, {"gateway_usage_events", "experiment"}, {"gateway_usage_events", "variant"}, {"gateway_usage_events", "client_version"}} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, c.table, c.column).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s.%s missing: %v", c.table, c.column, err)
		}
	}
}
