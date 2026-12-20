package app

import (
	"encoding/json"
	"testing"

	"github.com/tidert/tidert/gateway/internal/config"
)

func TestModelsPublic_PrivateByDefaultAndAnonymizedWhenOptedIn(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)

	privateGw := newGateway(t, func(c *config.Config) {
		id.trust(c)
	})
	privateGw.routeAs(up, "qwen-coder", "qwen-coder-real", id.token(t, "admin-1", "roles", []string{"admin"}))
	if code, _ := privateGw.do("GET", "/v1/models", nil); code != 401 {
		t.Fatalf("expected 401 on GET /v1/models when ModelsPublic is false, got %d", code)
	}

	publicGw := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.ModelsPublic = true
		c.APIKeysEnabled = true
	})
	adminToken := id.token(t, "admin-1", "roles", []string{"admin"})
	publicGw.routeAs(up, "qwen-coder", "qwen-coder-real", adminToken)

	code, out := publicGw.do("GET", "/v1/models?view=internal", nil)
	if code != 200 {
		t.Fatalf("expected 200 on anonymous GET /v1/models when ModelsPublic=true, got %d: %s", code, out)
	}
	var list struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(out, &list); err != nil || len(list.Data) == 0 {
		t.Fatalf("unexpected public /v1/models payload: %s", out)
	}
	for _, m := range list.Data {
		if m["id"] == "qwen-coder" {
			if _, leaked := m["real_model_id"]; leaked {
				t.Fatalf("anonymous ?view=internal leaked real_model_id: %+v", m)
			}
			if _, leaked := m["provider_slug"]; leaked {
				t.Fatalf("anonymous ?view=internal leaked provider_slug: %+v", m)
			}
		}
	}

	if code, _ := publicGw.do("GET", "/v1/models", nil, "Authorization", "Bearer bad-token"); code != 401 {
		t.Fatalf("bad token must still fail with 401 when ModelsPublic=true, got %d", code)
	}

	userJWT := bearer(id.token(t, "dev-1"))
	_, chatOnlyKey := publicGw.createKey(userJWT, "chat:write")
	if code, _ := publicGw.do("GET", "/v1/models", nil, "X-Api-Key", chatOnlyKey.Token); code != 403 {
		t.Fatalf("key without models:read must still return 403, got %d", code)
	}

	code, out = publicGw.do("GET", "/v1/models?view=internal", nil, userJWT...)
	if code != 200 {
		t.Fatalf("authenticated GET /v1/models?view=internal: %d %s", code, out)
	}
	list.Data = nil
	_ = json.Unmarshal(out, &list)
	foundCapabilities := false
	for _, m := range list.Data {
		if m["id"] == "qwen-coder" {
			if _, ok := m["capabilities"]; ok {
				foundCapabilities = true
			}
			if _, leaked := m["real_model_id"]; leaked {
				t.Fatalf("non-admin ?view=internal must not expose real_model_id: %+v", m)
			}
		}
	}
	if !foundCapabilities {
		t.Fatalf("expected authenticated ?view=internal to include capabilities, got %s", out)
	}

	code, out = publicGw.do("GET", "/v1/models?view=internal", nil, bearer(adminToken)...)
	if code != 200 {
		t.Fatalf("admin GET /v1/models?view=internal: %d %s", code, out)
	}
	list.Data = nil
	_ = json.Unmarshal(out, &list)
	foundInternal := false
	for _, m := range list.Data {
		if m["id"] == "qwen-coder" && m["real_model_id"] == "qwen-coder-real" {
			foundInternal = true
		}
	}
	if !foundInternal {
		t.Fatalf("expected admin ?view=internal to include real_model_id, got %s", out)
	}
}
