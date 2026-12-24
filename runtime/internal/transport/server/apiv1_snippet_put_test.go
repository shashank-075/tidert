package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/usersnippets"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1_PutSnippetTwiceKeepsOneSnippetAtThatName(t *testing.T) {
	x := newV1Harness(t)
	if err := x.d.gdb.AutoMigrate(&models.UserSnippet{}); err != nil {
		t.Fatal(err)
	}
	x.d.userSnippets = usersnippets.NewStore(x.d.gdb)
	x.d.appMgr = skillApps{&fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"desk": {Definition: &schema.AppDefinition{}}}}}
	id, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", id).Update("agents", `["desk"]`)
	as := func(user string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: user}
	}
	list := func(user string) []any {
		rec, out := x.do(t, "GET", "/v1/agents/desk/snippets", as(user), "")
		if rec.Code != http.StatusOK {
			t.Fatalf("list: %d %v", rec.Code, out)
		}
		data, _ := out["data"].([]any)
		return data
	}

	rec, first := x.do(t, "PUT", "/v1/agents/desk/snippets/greeting", as("ada"), `{"title":"Hello","body":"Hi there"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %v", rec.Code, first)
	}
	rec, second := x.do(t, "PUT", "/v1/agents/desk/snippets/greeting", as("ada"), `{"title":"Hello","body":"Hello again"}`)
	if rec.Code != http.StatusOK || second["id"] != first["id"] || second["body"] != "Hello again" {
		t.Fatalf("the same PUT made another snippet: %d %v then %v", rec.Code, first, second)
	}
	if got := list("ada"); len(got) != 1 {
		t.Fatalf("one name, %d snippets: %v", len(got), got)
	}
	if rec, out := x.do(t, "PUT", "/v1/agents/desk/snippets/"+first["id"].(string), as("ada"), `{"title":"Hello","body":"by id"}`); rec.Code != http.StatusOK || out["body"] != "by id" {
		t.Fatalf("PUT on the id from the list: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "PUT", "/v1/agents/desk/snippets/greeting", as("bob"), `{"title":"Mine","body":"Bob's"}`); rec.Code != http.StatusCreated || out["id"] == first["id"] {
		t.Fatalf("another user's snippet with the same name: %d %v", rec.Code, out)
	}
	if len(list("ada")) != 1 || len(list("bob")) != 1 {
		t.Fatal("each user keeps their own snippet")
	}
	if rec, out := x.do(t, "PUT", "/v1/agents/desk/snippets/long", as("ada"), `{"title":"`+strings.Repeat("é", 201)+`","body":"x"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a title of 201 characters: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "PUT", "/v1/agents/desk/snippets/greeting", as("ada"), `{"title":"Hello","body":"x","emoji":"`+strings.Repeat("🙂", 17)+`"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("an emoji of 17 characters on an update: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "DELETE", "/v1/agents/desk/snippets/greeting", as("ada"), ""); rec.Code != http.StatusOK {
		t.Fatalf("delete by name: %d %v", rec.Code, out)
	}
	if len(list("ada")) != 0 || len(list("bob")) != 1 {
		t.Fatal("deleting ada's snippet touched bob's")
	}
}
