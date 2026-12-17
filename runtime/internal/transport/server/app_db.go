package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "github.com/glebarez/go-sqlite"

	appdbmod "github.com/tidert/tidert/runtime/internal/infrastructure/modules/appdb"
)

const appDBFile = ".appdb/app.sqlite"

var appDBs sync.Map

func openAppDB(home string) (*sql.DB, error) {
	if home == "" {
		return nil, errors.New("this app has no folder to keep its database in")
	}
	path := filepath.Join(home, appDBFile)
	if v, ok := appDBs.Load(path); ok {
		return v.(*sql.DB), nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=trusted_schema(0)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if v, loaded := appDBs.LoadOrStore(path, db); loaded {
		_ = db.Close()
		return v.(*sql.DB), nil
	}
	return db, nil
}

func returnsRows(stmt string) bool {
	s := strings.ToUpper(strings.TrimLeft(stmt, " \t\r\n("))
	for _, k := range []string{"SELECT", "WITH", "PRAGMA", "VALUES", "EXPLAIN"} {
		if strings.HasPrefix(s, k) {
			return true
		}
	}
	return strings.Contains(s, " RETURNING ")
}

func stripAppDBSQL(q string) string {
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
			qch := c
			i++
			for i < len(rs) {
				if rs[i] == qch {
					if i+1 < len(rs) && rs[i+1] == qch {
						i += 2
						continue
					}
					break
				}
				i++
			}
			b.WriteByte(' ')
		case c == '[':
			i++
			for i < len(rs) && rs[i] != ']' {
				i++
			}
			b.WriteByte(' ')
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

func guardAppDBSQL(stmt string) error {
	cleaned := strings.ToUpper(stripAppDBSQL(stmt))
	for _, part := range strings.Split(cleaned, ";") {
		fields := strings.FieldsFunc(part, func(r rune) bool {
			return !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_')
		})
		if len(fields) == 0 {
			continue
		}
		for i, tok := range fields {
			switch tok {
			case "ATTACH", "DETACH", "LOAD_EXTENSION":
				return fmt.Errorf("SQLite %s is forbidden in app database", tok)
			case "VACUUM":
				for _, next := range fields[i+1:] {
					if next == "INTO" {
						return errors.New("SQLite VACUUM INTO is forbidden in app database")
					}
				}
			case "PRAGMA":
				if i+1 < len(fields) {
					switch fields[i+1] {
					case "WRITABLE_SCHEMA", "TRUSTED_SCHEMA", "TEMP_STORE_DIRECTORY", "DATA_STORE_DIRECTORY", "DATABASE_LIST":
						return fmt.Errorf("SQLite PRAGMA %s is forbidden in app database", fields[i+1])
					}
				}
			}
		}
	}
	return nil
}

func runOnAppDB(ctx context.Context, db *sql.DB, stmt string, params []any) (*appdbmod.SQLResult, error) {
	if err := guardAppDBSQL(stmt); err != nil {
		return nil, err
	}
	if returnsRows(stmt) {
		rows, err := db.QueryContext(ctx, stmt, params...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		cols, err := rows.Columns()
		if err != nil {
			return nil, err
		}
		out := []map[string]any{}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				return nil, err
			}
			row := make(map[string]any, len(cols))
			for i, c := range cols {
				if b, ok := vals[i].([]byte); ok {
					row[c] = string(b)
				} else {
					row[c] = vals[i]
				}
			}
			out = append(out, row)
			if len(out) >= 10000 {
				break
			}
		}
		return &appdbmod.SQLResult{Rows: out}, rows.Err()
	}
	res, err := db.ExecContext(ctx, stmt, params...)
	if err != nil {
		return nil, err
	}
	n, _ := res.RowsAffected()
	return &appdbmod.SQLResult{RowsWritten: n}, nil
}

func (d *Daemon) databaseHome(ctx context.Context, appID, sessionWD string) string {
	if d.appMgr == nil || appID == "" {
		return sessionWD
	}
	app, err := d.appMgr.Get(ctx, appID)
	if err != nil || app == nil || app.Meta == nil || app.BundleDir == "" || app.Meta.Origin != "studio" {
		return sessionWD
	}
	return app.BundleDir
}

func (d *Daemon) runAppSQL(ctx context.Context, appID, sessionID, userID, stmt string) (*appdbmod.SQLResult, error) {
	if userID != "" {
		ctx = withUserID(ctx, userID)
	}
	wd, err := d.sessionWorkdir(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	db, err := openAppDB(d.databaseHome(ctx, appID, wd))
	if err != nil {
		return nil, fmt.Errorf("app database: %w", err)
	}
	return runOnAppDB(ctx, db, stmt, nil)
}
