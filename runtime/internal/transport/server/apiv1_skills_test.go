package server

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/userskills"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

type skillApps struct{ *fakeAppMgr }

func (f skillApps) GetApp(_ context.Context, id string) (*appmgr.App, error) {
	if f.apps[id] == nil {
		return nil, appmgr.ErrAppNotFound
	}
	return &appmgr.App{AppID: id, Name: id, Enabled: true}, nil
}

func TestAPIv1_Skills(t *testing.T) {
	x := newV1Harness(t)
	if err := x.d.gdb.AutoMigrate(&models.UserSkill{}); err != nil {
		t.Fatal(err)
	}
	app := func(allow bool) *appmgr.RuntimeApp {
		return &appmgr.RuntimeApp{Definition: &schema.AppDefinition{Dev: &schema.DevBlock{AllowUserSkills: allow}}}
	}
	x.d.logger = slog.New(slog.DiscardHandler)
	x.d.userSkills = userskills.NewStore(x.d.gdb)
	x.d.appMgr = skillApps{&fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"desk": app(true), "closed": app(false), "private": app(true)}}}
	id, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", id).Update("agents", `["desk","closed"]`)
	as := func(user string) map[string]string {
		h := map[string]string{"Authorization": "Bearer " + sk}
		if user != "" {
			h[v1UserHeader] = user
		}
		return h
	}
	want := func(status int, method, path, user, body string) map[string]any {
		t.Helper()
		rec, out := x.do(t, method, path, as(user), body)
		if rec.Code != status {
			t.Fatalf("%s %s as %q: %d %s, want %d", method, path, user, rec.Code, rec.Body.String(), status)
		}
		return out
	}

	first := want(http.StatusCreated, "PUT", "/v1/agents/desk/skills/titles", "ada", `{"description":"When naming a loan","instructions":"Never write the member's name."}`)
	if first["name"] != "titles" || first["updated_at"] == "" {
		t.Fatalf("created: %v", first)
	}
	want(http.StatusOK, "PUT", "/v1/agents/desk/skills/titles", "ada", `{"description":"When naming a loan","instructions":"Write the title only."}`)

	list := want(http.StatusOK, "GET", "/v1/agents/desk/skills", "ada", "")["data"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["instructions"] != nil {
		t.Fatalf("the list holds each skill once, without its instructions: %v", list)
	}
	if one := want(http.StatusOK, "GET", "/v1/agents/desk/skills/titles", "ada", ""); one["instructions"] != "Write the title only." {
		t.Fatalf("read back: %v", one)
	}

	want(http.StatusCreated, "PUT", "/v1/agents/desk/skills/letters", "bob", `{"description":"d","instructions":"b"}`)
	want(http.StatusNotFound, "GET", "/v1/agents/desk/skills/titles", "bob", "")
	want(http.StatusNotFound, "DELETE", "/v1/agents/desk/skills/titles", "bob", "")

	want(http.StatusUnprocessableEntity, "GET", "/v1/agents/desk/skills", "", "")
	want(http.StatusNotFound, "GET", "/v1/agents/private/skills", "ada", "")
	want(http.StatusForbidden, "PUT", "/v1/agents/closed/skills/titles", "ada", `{"description":"d","instructions":"b"}`)
	want(http.StatusUnprocessableEntity, "PUT", "/v1/agents/desk/skills/Two%20words", "ada", `{"description":"d","instructions":"b"}`)
	want(http.StatusUnprocessableEntity, "PUT", "/v1/agents/desk/skills/x", "ada", `{"description":" ","instructions":"b"}`)
	want(http.StatusUnprocessableEntity, "PUT", "/v1/agents/desk/skills/x", "ada", `{"description":"d","instructions":""}`)
	want(http.StatusUnprocessableEntity, "PUT", "/v1/agents/desk/skills/x", "ada", `{"description":"`+strings.Repeat("a", 301)+`","instructions":"b"}`)

	want(http.StatusOK, "DELETE", "/v1/agents/desk/skills/titles", "ada", "")
	want(http.StatusNotFound, "DELETE", "/v1/agents/desk/skills/titles", "ada", "")

	want(http.StatusCreated, "PUT", "/v1/agents/desk/skills/titles", "ada", `{"description":"d","instructions":"b"}`)
	want(http.StatusOK, "DELETE", "/v1/users/ada", "", "")
	var left []models.UserSkill
	x.d.gdb.Find(&left)
	if len(left) != 1 || left[0].Name != "letters" {
		t.Fatalf("deleting a user erases their skills and no one else's: %+v", left)
	}
}

func TestUserSkillLayer_OnlyInTheAppsThatAllowIt(t *testing.T) {
	x := newV1Harness(t)
	if err := x.d.gdb.AutoMigrate(&models.UserSkill{}); err != nil {
		t.Fatal(err)
	}
	def := &schema.AppDefinition{Dev: &schema.DevBlock{AllowUserSkills: true}}
	x.d.userSkills = userskills.NewStore(x.d.gdb)
	x.d.appMgr = &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"desk": {Definition: def}}}
	ctx := context.Background()
	saved, _, err := x.d.userSkills.Put(ctx, "ada", "desk", "titles", "When naming a loan", "Write the title only.")
	if err != nil {
		t.Fatal(err)
	}
	l := userSkillLayer{d: x.d}

	list := l.UserSkills("desk", "ada")
	if len(list) != 1 || list[0].Command != "/titles" || list[0].Content != "" || list[0].Updated != skillVersion(saved.UpdatedAt) {
		t.Fatalf("what the agent is told: %+v", list)
	}
	if got, found, err := l.Load(ctx, "desk", "ada", "/titles"); err != nil || !found || got.Content != "Write the title only." || got.Updated != list[0].Updated {
		t.Fatalf("loaded %+v found=%v err=%v", got, found, err)
	}
	def.Dev.AllowUserSkills = false
	if _, found, _ := l.Load(ctx, "desk", "ada", "/titles"); found || l.UserSkills("desk", "ada") != nil {
		t.Fatal("an app that stops allowing user skills still uses them")
	}
}
