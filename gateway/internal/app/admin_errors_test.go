package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
)

func TestAdminErrors_AConstraintIsAClearClientErrorNeverRawSQL(t *testing.T) {
	up := newUpstream(t)
	g := newGateway(t, nil)
	g.route(up, "m1", "up-model")
	_, out := g.do("GET", "/admin/credentials", nil, g.adminAuth...)
	var creds struct {
		Rows []map[string]any `json:"rows"`
	}
	_ = json.Unmarshal(out, &creds)
	credID := creds.Rows[0]["id"].(string)
	g.admin("POST", "/admin/credential-categories", map[string]any{"slug": "dup", "name": "Dup"})

	for _, c := range []struct {
		what, method, path string
		body               map[string]any
		status             int
		code, mentions     string
	}{
		{"a route without its provider model", "POST", "/admin/routes", map[string]any{"model_alias": "m2", "credential_id": credID}, 400, "missing_field", "real_model_id"},
		{"a route on a credential that does not exist", "POST", "/admin/routes", map[string]any{"model_alias": "m2", "credential_id": "00000000-0000-4000-8000-000000000000", "real_model_id": "x"}, 400, "unknown_reference", "credential_id"},
		{"a category slug taken twice", "POST", "/admin/credential-categories", map[string]any{"slug": "dup", "name": "Again"}, 409, "already_exists", "slug"},
	} {
		code, body := g.do(c.method, c.path, c.body, g.adminAuth...)
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		if code != c.status || e.Error.Code != c.code || !bytes.Contains([]byte(e.Error.Message), []byte(c.mentions)) {
			t.Errorf("%s: %d %s, want %d %s naming %s", c.what, code, body, c.status, c.code, c.mentions)
		}
		for _, leak := range []string{"constraint", "SQL", "gateway_", "(1299)", "(2067)"} {
			if bytes.Contains(body, []byte(leak)) {
				t.Errorf("%s: the answer shows the database's own words %q: %s", c.what, leak, body)
			}
		}
	}
	if code, _ := g.do("GET", "/v1/models", nil); code != http.StatusOK {
		t.Fatalf("/v1/models: %d", code)
	}
}
