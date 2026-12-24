package runtime

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

func fakeJWT(payloadJSON string) string {
	return "h." + base64.RawURLEncoding.EncodeToString([]byte(payloadJSON)) + ".s"
}

func allSections(e *Engine, in TurnInput, agent *schema.Agent, app *appmgr.RuntimeApp, snap sessionstore.SessionSnapshot) string {
	stable, turn := e.contextSections(in, agent, app, snap)
	return strings.TrimSpace(stable + "\n\n" + turn)
}

func TestDecodeJWTClaims(t *testing.T) {
	jwt := fakeJWT(`{"sub":"u1","name":"Alex","region":"EU-West","roles":["admin","billing"]}`)
	c := decodeJWTClaims(jwt)
	if c["name"] != "Alex" || c["region"] != "EU-West" {
		t.Fatalf("claims not decoded: %+v", c)
	}
	if decodeJWTClaims("") != nil || decodeJWTClaims("notajwt") != nil {
		t.Errorf("malformed token must decode to nil")
	}
}

func TestContextSectionsText_EndToEnd(t *testing.T) {
	jwt := fakeJWT(`{"sub":"u1","name":"Alex","region":"EU-West","locale":"fr-FR","roles":["admin"]}`)
	app := &appmgr.RuntimeApp{
		Meta: &appmgr.App{AppID: "app1", Enabled: true},
		Definition: &schema.AppDefinition{
			App: schema.AppMeta{AppID: "app1", Name: "Demo", Version: "1.0"},
			Context: &schema.ContextBlock{Sections: []schema.ContextSection{
				{ID: "user", Builtin: "user", Priority: 1},
				{ID: "greeting", Title: "Context", Template: "User {{user.name}} ({{user.region}}) in {{app.name}} on {{date}}.", Priority: 2},
				{ID: "eu_only", Text: "GDPR applies.", When: "user.region", Priority: 3},
			}},
		},
	}
	agent := &schema.Agent{ID: "main", Role: "coordinator", Context: &schema.ContextBlock{
		Sections: []schema.ContextSection{{ID: "policy", Text: "Be concise.", Priority: 4}},
	}}
	snap := sessionstore.SessionSnapshot{Goal: "ship it", ActiveMode: "build", TurnCount: 2}
	in := TurnInput{UserID: "u1", UserJWT: jwt}

	out := allSections(&Engine{}, in, agent, app, snap)
	for _, w := range []string{"Alex", "EU-West", "fr-FR", "Demo", "GDPR applies.", "Be concise."} {
		if !strings.Contains(out, w) {
			t.Errorf("rendered context missing %q:\n%s", w, out)
		}
	}

	if strings.Index(out, "Be concise.") < strings.Index(out, "GDPR applies.") {
		t.Errorf("agent section must come after app sections:\n%s", out)
	}
}

func TestContextSectionsText_NoBlockEmpty(t *testing.T) {
	app := &appmgr.RuntimeApp{Definition: &schema.AppDefinition{App: schema.AppMeta{AppID: "a"}}}
	out := allSections(&Engine{}, TurnInput{UserID: "u"}, &schema.Agent{ID: "main"}, app, sessionstore.SessionSnapshot{})
	if out != "" {
		t.Errorf("no context block → empty, got %q", out)
	}
}

func TestContextSectionsText_WhenGateDropsWhenAbsent(t *testing.T) {

	jwt := fakeJWT(`{"sub":"u1","name":"Sam"}`)
	app := &appmgr.RuntimeApp{Definition: &schema.AppDefinition{
		App: schema.AppMeta{AppID: "a", Name: "App"},
		Context: &schema.ContextBlock{Sections: []schema.ContextSection{
			{ID: "eu_only", Text: "GDPR applies.", When: "user.region"},
			{ID: "user", Builtin: "user"},
		}},
	}}
	out := allSections(&Engine{}, TurnInput{UserID: "u1", UserJWT: jwt}, &schema.Agent{ID: "m"}, app, sessionstore.SessionSnapshot{})
	if strings.Contains(out, "GDPR") {
		t.Errorf("when-absent section must drop:\n%s", out)
	}
	if !strings.Contains(out, "Sam") {
		t.Errorf("user section should still render:\n%s", out)
	}
}

func TestContextSectionsText_TheAgentSeesItsUsersTimeZone(t *testing.T) {
	app := &appmgr.RuntimeApp{
		Meta: &appmgr.App{AppID: "app1", Enabled: true},
		Definition: &schema.AppDefinition{
			App: schema.AppMeta{AppID: "app1", Name: "Demo", Version: "1.0"},
			Context: &schema.ContextBlock{Sections: []schema.ContextSection{
				{ID: "when", Builtin: "datetime", Priority: 1},
				{ID: "user", Builtin: "user", Priority: 2},
			}},
		},
	}
	e := &Engine{UserTimezone: func(userID string) string {
		if userID == "u1" {
			return "Pacific/Auckland"
		}
		return ""
	}}
	out := allSections(e, TurnInput{UserID: "u1", UserJWT: fakeJWT(`{"sub":"u1","name":"Alex"}`)}, nil, app, sessionstore.SessionSnapshot{})
	if !strings.Contains(out, "Pacific/Auckland") || !strings.Contains(out, "Timezone: Pacific/Auckland") {
		t.Fatalf("the date and the user block follow the user's own time zone:\n%s", out)
	}
	other := allSections(e, TurnInput{UserID: "u2", UserJWT: fakeJWT(`{"sub":"u2"}`)}, nil, app, sessionstore.SessionSnapshot{})
	if strings.Contains(other, "Auckland") {
		t.Fatalf("one user's time zone never leaks to another:\n%s", other)
	}
}
