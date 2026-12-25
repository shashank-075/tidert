package db

import (
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

type ConstraintKind int

const (
	Unique ConstraintKind = iota + 1
	NotNull
	ForeignKey
	Check
)

type Constraint struct {
	Kind    ConstraintKind
	Columns []string
	Name    string
}

var (
	pgKeyColumns = regexp.MustCompile(`^Key \(([^)]*)\)`)
	sqliteFailed = regexp.MustCompile(`(UNIQUE|NOT NULL|FOREIGN KEY|CHECK) constraint failed(?::\s*([^()\[\]]+?))?\s*(?:\(\d+\)|\[|$)`)
	sqliteKindOf = map[string]ConstraintKind{"UNIQUE": Unique, "NOT NULL": NotNull, "FOREIGN KEY": ForeignKey, "CHECK": Check}
	pgKindOfCode = map[string]ConstraintKind{"23505": Unique, "23502": NotNull, "23503": ForeignKey, "23514": Check}
)

func ConstraintOf(err error) (Constraint, bool) {
	if err == nil {
		return Constraint{}, false
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		kind, ok := pgKindOfCode[pg.Code]
		if !ok {
			return Constraint{}, false
		}
		c := Constraint{Kind: kind, Name: pg.ConstraintName}
		if pg.ColumnName != "" {
			c.Columns = []string{pg.ColumnName}
		} else if m := pgKeyColumns.FindStringSubmatch(pg.Detail); m != nil {
			c.Columns = splitColumns(m[1])
		}
		return c, true
	}
	m := sqliteFailed.FindStringSubmatch(strings.TrimSpace(err.Error()))
	if m == nil {
		return Constraint{}, false
	}
	c := Constraint{Kind: sqliteKindOf[m[1]]}
	if m[2] != "" {
		if c.Kind == Check {
			c.Name = strings.TrimSpace(m[2])
		} else {
			c.Columns = splitColumns(m[2])
		}
	}
	return c, true
}

func splitColumns(list string) []string {
	var out []string
	for _, part := range strings.Split(list, ",") {
		part = strings.TrimSpace(part)
		if i := strings.LastIndex(part, "."); i >= 0 {
			part = part[i+1:]
		}
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}
