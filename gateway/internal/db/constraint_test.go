package db

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestConstraintOf_ReadsPostgresAndSQLiteViolations(t *testing.T) {
	cases := []struct {
		err  error
		want Constraint
	}{
		{&pgconn.PgError{Code: "23505", ConstraintName: "gateway_routes_alias_cred", Detail: "Key (model_alias, credential_id)=(m1, 42) already exists."}, Constraint{Kind: Unique, Columns: []string{"model_alias", "credential_id"}, Name: "gateway_routes_alias_cred"}},
		{fmt.Errorf("insert: %w", &pgconn.PgError{Code: "23502", ColumnName: "real_model_id"}), Constraint{Kind: NotNull, Columns: []string{"real_model_id"}}},
		{&pgconn.PgError{Code: "23503", ConstraintName: "fk_cred", Detail: `Key (credential_id)=(7c1e) is not present in table "gateway_credentials".`}, Constraint{Kind: ForeignKey, Columns: []string{"credential_id"}, Name: "fk_cred"}},
		{&pgconn.PgError{Code: "23514", ConstraintName: "priority_positive"}, Constraint{Kind: Check, Name: "priority_positive"}},
		{errors.New("constraint failed: NOT NULL constraint failed: gateway_routes.real_model_id (1299)"), Constraint{Kind: NotNull, Columns: []string{"real_model_id"}}},
		{errors.New("constraint failed: UNIQUE constraint failed: gateway_routes.model_alias, gateway_routes.credential_id (2067)"), Constraint{Kind: Unique, Columns: []string{"model_alias", "credential_id"}}},
		{errors.New("constraint failed: FOREIGN KEY constraint failed (787)"), Constraint{Kind: ForeignKey}},
		{errors.New("constraint failed: UNIQUE constraint failed: gateway_credential_categories.slug (1555) [sqlite: INSERT INTO gateway_credential_categories (slug) VALUES (?)]"), Constraint{Kind: Unique, Columns: []string{"slug"}}},
		{errors.New("constraint failed: FOREIGN KEY constraint failed [sqlite: INSERT INTO gateway_routes (id) VALUES (?)]"), Constraint{Kind: ForeignKey}},
		{errors.New("constraint failed: CHECK constraint failed: priority_positive (275)"), Constraint{Kind: Check, Name: "priority_positive"}},
	}
	for _, c := range cases {
		got, ok := ConstraintOf(c.err)
		if !ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: got %+v %v, want %+v", c.err, got, ok, c.want)
		}
	}
	for _, err := range []error{nil, errors.New("connection refused"), &pgconn.PgError{Code: "42P01"}} {
		if c, ok := ConstraintOf(err); ok {
			t.Errorf("%v read as a constraint: %+v", err, c)
		}
	}
}
