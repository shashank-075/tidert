package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/policy"
	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	persistdb "github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/platform/config"
)

type deskHarness struct {
	d *Daemon
	h http.Handler
}

func newDeskHarness(t *testing.T) *deskHarness {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.PublicProject{}, &models.PublicProjectKey{}, &models.PublicEndUser{}, &models.PublicEndUserSession{}, &models.PublicUsage{}); err != nil {
		t.Fatal(err)
	}
	// As the daemon runs: lookups answer from memory until a write moves their
	// table, so every refusal below is also checked against a warm cache.
	if err := persistdb.TrackVersions(db); err != nil {
		t.Fatal(err)
	}
	publicapi.UseVersions(tableVersions{})
	d := &Daemon{gdb: db, cfg: &config.Config{PublicAPI: config.PublicAPI{Enabled: true}}}
	r := chi.NewRouter()
	d.mountPublishedPublic(r)
	r.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		d.mountPublishedProjects(r)
	})
	return &deskHarness{d: d, h: r}
}

func (x *deskHarness) call(t *testing.T, method, path string, headers map[string]string, body string) (int, string) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if u := req.Header.Get("X-User-ID"); u != "" && req.Header.Get("Authorization") == "" {
		req.Header.Set("Authorization", "Bearer jwt-"+u)
	}
	rec := httptest.NewRecorder()
	x.h.ServeHTTP(rec, req)
	v1RecordSample(t, method, path, rec.Code, rec.Header().Get("Content-Type"), []byte(body), rec.Body.Bytes())
	return rec.Code, rec.Body.String()
}

// project creates an enabled project for user-a with the given patch and
// returns its id plus a fresh sk_ and pk_.
func (x *deskHarness) project(t *testing.T, patch string) (id, sk, pk string) {
	t.Helper()
	owner := map[string]string{"X-User-ID": "user-a"}
	_, body := x.call(t, "POST", "/api/published-projects", owner, `{"name":"P"}`)
	var p struct{ ID string }
	_ = json.Unmarshal([]byte(body), &p)
	if code, body := x.call(t, "PATCH", "/api/published-projects/"+p.ID, owner, patch); code != http.StatusOK {
		t.Fatalf("patch: %d %s", code, body)
	}
	key := func(kind string) string {
		_, body := x.call(t, "POST", "/api/published-projects/"+p.ID+"/keys", owner, `{"kind":"`+kind+`"}`)
		var k struct{ Key string }
		_ = json.Unmarshal([]byte(body), &k)
		return k.Key
	}
	return p.ID, key("sk"), key("pk")
}

func TestPublishedDesk_ServerTokenExchange(t *testing.T) {
	x := newDeskHarness(t)
	id, sk, pk := x.project(t, `{"enabled":true}`)
	auth := func(k string) map[string]string { return map[string]string{"Authorization": "Bearer " + k} }

	code, body := x.call(t, "POST", "/api/public/projects/token", auth(sk), `{"user_id":"cust-1","email":"a@b.c"}`)
	if code != http.StatusOK {
		t.Fatalf("exchange: %d %s", code, body)
	}
	var out struct {
		Token     string `json:"token"`
		EndUserID string `json:"end_user_id"`
	}
	_ = json.Unmarshal([]byte(body), &out)
	c, err := publicapi.VerifyEndUserToken(x.d.endUserTokenKey(), out.Token, time.Now())
	if err != nil || c.ProjectID != id || c.EndUserID != out.EndUserID {
		t.Fatalf("issued token does not verify: %+v %v", c, err)
	}
	_, again := x.call(t, "POST", "/api/public/projects/token", auth(sk), `{"user_id":"cust-1"}`)
	if !strings.Contains(again, out.EndUserID) {
		t.Errorf("same user_id must map to the same end user: %s", again)
	}

	withOrigin := auth(sk)
	withOrigin["Origin"] = "https://app.client.fr"
	if code, _ := x.call(t, "POST", "/api/public/projects/token", withOrigin, `{"user_id":"cust-1"}`); code != http.StatusForbidden {
		t.Errorf("sk_ used from a browser: %d", code)
	}
	for name, k := range map[string]string{"pk_": pk, "dk_": "dk_abc", "none": ""} {
		if code, _ := x.call(t, "POST", "/api/public/projects/token", auth(k), `{"user_id":"cust-1"}`); code != http.StatusUnauthorized {
			t.Errorf("exchange with %s: %d", name, code)
		}
	}

	owner := map[string]string{"X-User-ID": "user-a"}
	x.call(t, "PATCH", "/api/published-projects/"+id+"/users/"+out.EndUserID, owner, `{"disabled":true}`)
	if code, _ := x.call(t, "POST", "/api/public/projects/token", auth(sk), `{"user_id":"cust-1"}`); code != http.StatusForbidden {
		t.Errorf("token for a blocked end user: %d", code)
	}
	x.call(t, "PATCH", "/api/published-projects/"+id, owner, `{"enabled":false}`)
	if code, _ := x.call(t, "POST", "/api/public/projects/token", auth(sk), `{"user_id":"cust-2"}`); code != http.StatusForbidden {
		t.Errorf("token for a disabled project: %d", code)
	}
}

func TestPublishedDesk_GuestToken(t *testing.T) {
	x := newDeskHarness(t)
	id, sk, pk := x.project(t, `{"enabled":true,"origins":["https://app.client.fr"]}`)
	guest := func(key, origin string) map[string]string {
		return map[string]string{"X-Runtime-Key": key, "Origin": origin}
	}
	if code, _ := x.call(t, "POST", "/api/public/projects/guest", guest(pk, "https://app.client.fr"), `{"device_id":"5b2e8a14-7d03-4c91-a6e5-3f18b0c27d49"}`); code != http.StatusForbidden {
		t.Errorf("guest while guests are off: %d", code)
	}
	x.call(t, "PATCH", "/api/published-projects/"+id, map[string]string{"X-User-ID": "user-a"}, `{"settings":{"guests":true}}`)

	if code, body := x.call(t, "POST", "/api/public/projects/guest", guest(pk, "https://app.client.fr"), `{"device_id":"5b2e8a14-7d03-4c91-a6e5-3f18b0c27d49"}`); code != http.StatusOK || !strings.Contains(body, publicapi.TokenPrefix) {
		t.Errorf("guest on an allowed origin: %d %s", code, body)
	}
	if code, _ := x.call(t, "POST", "/api/public/projects/guest", guest(pk, "https://evil.example"), `{"device_id":"5b2e8a14-7d03-4c91-a6e5-3f18b0c27d49"}`); code != http.StatusForbidden {
		t.Errorf("guest from another site: %d", code)
	}
	if code, _ := x.call(t, "POST", "/api/public/projects/guest", guest(sk, "https://app.client.fr"), `{"device_id":"5b2e8a14-7d03-4c91-a6e5-3f18b0c27d49"}`); code != http.StatusUnauthorized {
		t.Errorf("guest with sk_: %d", code)
	}
	if code, _ := x.call(t, "POST", "/api/public/projects/guest", guest(pk, "https://app.client.fr"), `{}`); code != http.StatusBadRequest {
		t.Errorf("guest without device id: %d", code)
	}
	if code, _ := x.call(t, "POST", "/api/public/projects/guest", guest(pk, "https://app.client.fr"), `{"device_id":"d1"}`); code != http.StatusBadRequest {
		t.Errorf("a short, guessable device id: %d", code)
	}
	var users []models.PublicEndUser
	x.d.gdb.Find(&users, "project_id = ?", id)
	for _, u := range users {
		if strings.Contains(u.ExternalID, "5b2e8a14") {
			t.Errorf("the device secret is stored as is: %s", u.ExternalID)
		}
	}

	// A guest made before the secret was hashed keeps its account.
	legacy := "0c9d82f7-a514-4a6f-b3e1-7c1e5b9044d2"
	x.d.gdb.Create(&models.PublicEndUser{ID: "legacyguest", ProjectID: id, ExternalID: "guest:" + legacy, Kind: publicapi.UserGuest})
	_, body := x.call(t, "POST", "/api/public/projects/guest", guest(pk, "https://app.client.fr"), `{"device_id":"`+legacy+`"}`)
	if !strings.Contains(body, `"end_user_id":"legacyguest"`) {
		t.Errorf("legacy guest not found again: %s", body)
	}
	var moved models.PublicEndUser
	x.d.gdb.First(&moved, "id = ?", "legacyguest")
	if moved.ExternalID != publicapi.GuestExternalID(legacy) {
		t.Errorf("legacy guest not moved to the hash: %s", moved.ExternalID)
	}
}

func TestPublishedDesk_SignOutEndsTokensAtOnce(t *testing.T) {
	x := newDeskHarness(t)
	id, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", id).Update("agents", `["support"]`)
	auth := map[string]string{"Authorization": "Bearer " + sk}
	_, body := x.call(t, "POST", "/api/public/projects/token", auth, `{"user_id":"maaq-3a9d6e2c"}`)
	var out struct {
		Token     string `json:"token"`
		EndUserID string `json:"end_user_id"`
	}
	_ = json.Unmarshal([]byte(body), &out)
	if _, err := x.d.exchangeEndUserToken(context.Background(), out.Token); err != nil {
		t.Fatalf("fresh token refused: %v", err)
	}
	owner := map[string]string{"X-User-ID": "user-a"}
	if code, b := x.call(t, "PATCH", "/api/published-projects/"+id+"/users/"+out.EndUserID, owner, `{"sign_out":true}`); code != http.StatusNoContent {
		t.Fatalf("sign out: %d %s", code, b)
	}
	if _, err := x.d.exchangeEndUserToken(context.Background(), out.Token); err == nil {
		t.Error("a token given before the sign-out still works")
	}
	_, body = x.call(t, "POST", "/api/public/projects/token", auth, `{"user_id":"maaq-3a9d6e2c"}`)
	_ = json.Unmarshal([]byte(body), &out)
	if _, err := x.d.exchangeEndUserToken(context.Background(), out.Token); err != nil {
		t.Errorf("a new token after the sign-out is refused: %v", err)
	}
	if code, _ := x.call(t, "POST", "/api/public/projects/token", auth, `{"user_id":"bad id with spaces"}`); code != http.StatusBadRequest {
		t.Errorf("an invalid user id: %d", code)
	}
}

func TestOperatorKey_ActsForItsUsersAsTheAgentsPublisher(t *testing.T) {
	x := newDeskHarness(t)
	x.d.appMgr = &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{
		"support": {Meta: &appmgr.App{AppID: "support", PublisherUserID: "paul"}},
	}}
	sk, err := publicapi.New(x.d.gdb).CreateOperatorKey(context.Background(), []string{"support"}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, body := x.call(t, "POST", "/api/public/projects/token", map[string]string{"Authorization": "Bearer " + sk}, `{"user_id":"alice"}`)
	var out struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal([]byte(body), &out)
	if out.Token == "" {
		t.Fatalf("no token for a user of an operator key: %s", body)
	}
	id, err := x.d.exchangeEndUserToken(context.Background(), out.Token)
	if err != nil {
		t.Fatalf("the user of a key made with tided key create is refused: %v", err)
	}
	if owner, _ := id.Claims.Raw["owner"].(string); owner != "paul" {
		t.Fatalf("owner = %q, want the agent's publisher, whose secrets the agent reads", owner)
	}
	claims, err := publicapi.VerifyEndUserToken(x.d.endUserTokenKey(), out.Token, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	email, name := "alice@agency.test", "Alice Martin"
	if err := publicapi.New(x.d.gdb).SetEndUserProfile(context.Background(), claims.ProjectID, claims.EndUserID, &email, &name); err != nil {
		t.Fatal(err)
	}
	if id, err = x.d.exchangeEndUserToken(context.Background(), out.Token); err != nil || id.Claims.Email != email || id.Claims.Name != name {
		t.Fatalf("the gateway cannot show who the user is: %+v, %v", id, err)
	}
	st := publicapi.New(x.d.gdb)
	stranger, err := st.EnsureEndUser(context.Background(), claims.ProjectID, "channel-1", publicapi.UserToken, "")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := st.EndUserByID(context.Background(), claims.ProjectID, claims.EndUserID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.BillEndUserTo(context.Background(), stranger, owner); err != nil {
		t.Fatal(err)
	}
	raw := publicapi.MintEndUserToken(x.d.endUserTokenKey(), publicapi.EndUserClaims{ProjectID: claims.ProjectID, EndUserID: stranger.ID, Exp: time.Now().Add(time.Hour).Unix(), Gen: stranger.TokenGen})
	got, err := x.d.exchangeEndUserToken(context.Background(), raw)
	if err != nil || got.Claims.UserID != publicapi.EndUserPrincipal(stranger) || got.Claims.Billed == nil || got.Claims.Billed.ID != publicapi.EndUserPrincipal(owner) || got.Claims.Billed.Name != name {
		t.Fatalf("a stranger acts as themselves and counts as the owner's usage: %+v, %v", got, err)
	}
	who, principal := publicapi.EndUserPrincipal(stranger), publicapi.EndUserPrincipal(owner)
	if of, _ := x.d.endUserProfile(context.Background(), who)["visitor_of"].(map[string]any); of["external_id"] != "alice" || of["name"] != name || of["email"] != nil {
		t.Fatalf("the agent does not know who the stranger writes to: %v", of)
	}
	if !x.d.isVisitor(who) || x.d.isVisitor(principal) || !x.d.isVisitor("eu_nobody") || x.d.isVisitor("paul") {
		t.Fatal("who is a visitor")
	}
	x.d.appMgr = &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"support": {Meta: &appmgr.App{AppID: "support", PublisherUserID: "paul"}, Definition: &schema.AppDefinition{Tools: &schema.ToolsBlock{Capabilities: &schema.CapabilitiesConfig{
		Visitors: &schema.VisitorTools{Allow: []schema.CapabilityGrant{{Module: "mcp", Tools: []string{"free_slots"}}}},
	}}}}}}
	if l := x.d.lentToVisitor(context.Background(), who, "support", "shop", "free_slots"); l == nil || l.User != principal || l.Visitor != "channel-1" {
		t.Fatalf("a listed tool runs for the user written to: %+v", l)
	}
	for _, c := range [][2]string{{who, "refund"}, {principal, "free_slots"}} {
		if l := x.d.lentToVisitor(context.Background(), c[0], "support", "shop", c[1]); l != nil {
			t.Fatalf("%v was lent %+v", c, l)
		}
	}
	all := []policy.AvailableAction{{Module: "mcp_shop", Action: "free_slots"}, {Module: "mcp_shop", Action: "refund"}, {Module: "context_builder", Action: "ask_user"}}
	acts := registryActions{Apps: x.d.appMgr, Visitor: x.d.isVisitor}
	if got := acts.forVisitor("support", who, all); len(got) != 2 || got[1].Action != "ask_user" {
		t.Fatalf("a visitor's agent sees %+v", got)
	}
	if got := acts.forVisitor("support", principal, all); len(got) != 3 {
		t.Fatalf("the user's own agent sees %+v", got)
	}
	if err := st.BillEndUserTo(context.Background(), owner, &models.PublicEndUser{ID: "other", ProjectID: "another"}); !errors.Is(err, publicapi.ErrBadInput) {
		t.Fatalf("a user of another project pays: %v", err)
	}

	x.d.appMgr = &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{
		"support": {Meta: &appmgr.App{AppID: "support"}},
	}}
	localID, err := x.d.exchangeEndUserToken(context.Background(), out.Token)
	if err != nil {
		t.Fatalf("a locally installed agent without a publisher must still work with tided key create: %v", err)
	}
	if owner, _ := localID.Claims.Raw["owner"].(string); owner != "local" {
		t.Fatalf("local owner = %q, want local", owner)
	}

	x.d.appMgr = &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{}}
	if _, err := x.d.exchangeEndUserToken(context.Background(), out.Token); err == nil {
		t.Error("a key whose agent is not installed still acts")
	}
}
