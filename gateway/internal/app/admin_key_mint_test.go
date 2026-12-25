package app

import (
	"crypto/rand"
	"encoding/hex"
	"testing"

	"github.com/tidert/tidert/gateway/internal/config"
)

func TestAPIKeys_TheAdminKeyCreatesAKeyAsTheDocsShow(t *testing.T) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	adminKey := hex.EncodeToString(b)
	g := newGateway(t, func(c *config.Config) { c.APIKeysEnabled = true; c.AuthDisabled = false; c.AdminKey = adminKey })
	code, out := g.do("POST", "/v1/api-keys", map[string]any{"name": "Support assistant (production)", "expires_days": 365}, bearer(adminKey)...)
	if code != 201 {
		t.Fatalf("%d %s", code, out)
	}
}
