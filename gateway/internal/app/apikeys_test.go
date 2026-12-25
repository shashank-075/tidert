package app

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/config"
	"github.com/tidert/tidert/gateway/internal/db/dbtest"
)

type createdKey struct {
	Token  string   `json:"token"`
	ID     string   `json:"id"`
	Scopes []string `json:"scopes"`
}

func (g *gateway) createKey(auth []string, scopes ...string) (int, createdKey) {
	g.t.Helper()
	code, out := g.do("POST", "/v1/api-keys", map[string]any{"name": "k", "scopes": scopes}, auth...)
	var k createdKey
	_ = json.Unmarshal(out, &k)
	return code, k
}

func TestAPIKeys_AKeyCannotGrantMoreThanItHas(t *testing.T) {
	id := newIssuer(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c); c.APIKeysEnabled = true })
	user := bearer(id.token(t, "kate"))

	code, manager := g.createKey(user, "keys:manage", "keys:read")
	if code != 201 {
		t.Fatalf("the user creates a key-management key: %d", code)
	}
	viaKey := bearer(manager.Token)
	if code, k := g.createKey(viaKey, "chat:write"); code != 403 {
		t.Fatalf("a key without chat:write minted one with it: %d %v", code, k.Scopes)
	}
	if code, _ := g.createKey(viaKey, "keys:read"); code != 201 {
		t.Fatalf("a key can mint a key with a subset of its scopes: %d", code)
	}

	_, chat := g.createKey(user, "chat:write", "models:read")
	code, out := g.do("POST", "/v1/api-keys/"+chat.ID+"/rotate", nil, viaKey...)
	if code != 403 {
		t.Fatalf("a key rotated a stronger key and got its token: %d %s", code, out)
	}
	if code, _ := g.do("POST", "/v1/api-keys/"+chat.ID+"/rotate", nil, user...); code != 200 && code != 201 {
		t.Fatalf("the user still rotates their own keys: %d", code)
	}
}

func TestAPIKeys_ARevokedKeyStopsWorkingOnEveryInstance(t *testing.T) {
	if dbtest.Dialect() != "postgres" {
		t.Skip("several instances share a Postgres database")
	}
	id := newIssuer(t)
	var dsn string
	first := newGateway(t, func(c *config.Config) { id.trust(c); c.APIKeysEnabled = true; dsn = c.DatabaseURL })
	second := newGateway(t, func(c *config.Config) { id.trust(c); c.APIKeysEnabled = true; c.DatabaseURL = dsn })
	user := bearer(id.token(t, "liam"))
	_, key := first.createKey(user, "models:read")
	time.Sleep(300 * time.Millisecond)
	if code, out := second.do("GET", "/v1/models", nil, bearer(key.Token)...); code != 200 {
		t.Fatalf("the key works on the other instance: %d %s", code, out)
	}
	if code, _ := first.do("DELETE", "/v1/api-keys/"+key.ID, nil, user...); code/100 != 2 {
		t.Fatalf("revoke: %d", code)
	}
	eventually(t, "the other instance refuses the revoked key", func() bool {
		code, _ := second.do("GET", "/v1/models", nil, bearer(key.Token)...)
		return code == 401
	})
}

func TestAPIKeys_AKeyCanBeGivenTheScopeThatCountsTokens(t *testing.T) {
	id := newIssuer(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c); c.APIKeysEnabled = true })
	user := bearer(id.token(t, "nora"))
	code, k := g.createKey(user, "count_tokens:write")
	if code != 201 {
		t.Fatalf("a key with count_tokens:write: %d", code)
	}
	if code, out := g.do("POST", "/v1/count_tokens", map[string]any{"model": "m1", "messages": []map[string]any{{"role": "user", "content": "hi"}}}, bearer(k.Token)...); code == 403 {
		t.Fatalf("the key is refused on the route its scope opens: %s", out)
	}
}
