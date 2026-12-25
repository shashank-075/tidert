package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
)

type oauthBindingFixture struct {
	x        *v1Harness
	mu       sync.Mutex
	codes    []string
	claire   map[string]string
	mallory  map[string]string
	appBase  string
	provider *httptest.Server
}

func newOAuthBindingFixture(t *testing.T) *oauthBindingFixture {
	t.Helper()
	f := &oauthBindingFixture{x: newV1Harness(t), appBase: "https://app.example.com"}
	f.provider = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		f.codes = append(f.codes, r.Form.Get("code"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "token-for-" + r.Form.Get("code"), "token_type": "Bearer", "expires_in": 3600})
	}))
	t.Cleanup(f.provider.Close)
	if err := f.x.d.gdb.AutoMigrate(&models.Credential{}, &models.OAuthState{}); err != nil {
		t.Fatal(err)
	}
	sealer, err := mcpoauth.NewSealer(filepath.Join(t.TempDir(), "key"))
	if err != nil {
		t.Fatal(err)
	}
	f.x.d.mcpOAuth = mcpoauth.NewService(f.x.d.gdb, sealer)
	f.x.d.mcpOAuth.SetRedirectBase("https://runtime.example.com")
	def := &schema.AppDefinition{Tools: &schema.ToolsBlock{Modules: map[string]schema.ModuleBlock{"mcp": {Config: map[string]any{
		"servers": map[string]any{"crm": map[string]any{"url": "https://crm.example.com/mcp", "auth": map[string]any{
			"type": "oauth2", "provider": "crm", "client_id": "cid", "client_secret": "csecret",
			"authorize_url": f.provider.URL + "/authorize", "token_url": f.provider.URL + "/token",
		}}},
	}}}}}
	apps := skillApps{&fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"shop": {Definition: def}}}}
	f.x.d.appMgr = apps
	f.x.d.mcpCatalog = newMCPCatalog(nil, apps, f.x.d.mcpOAuth, nil)

	projID, sk, _ := f.x.project(t, `{"enabled":true}`)
	f.x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Updates(map[string]any{"agents": `["shop"]`, "origins": `["` + f.appBase + `"]`})
	for _, u := range []string{"claire", "mallory"} {
		if rec, out := f.x.do(t, "PUT", "/v1/users/"+u, map[string]string{"Authorization": "Bearer " + sk}, `{}`); rec.Code != http.StatusCreated {
			t.Fatalf("user %s: %d %v", u, rec.Code, out)
		}
	}
	f.claire = map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "claire"}
	f.mallory = map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "mallory"}
	return f
}

func (f *oauthBindingFixture) connect(t *testing.T, who map[string]string, body string) (state string, cookies []*http.Cookie) {
	t.Helper()
	rec, out := f.x.do(t, "POST", "/v1/agents/shop/connectors/crm/connect", who, body)
	if rec.Code != http.StatusOK || out["status"] != "pending" {
		t.Fatalf("connect: %d %v", rec.Code, out)
	}
	state, _ = out["state"].(string)
	return state, rec.Result().Cookies()
}

func (f *oauthBindingFixture) callback(code, state string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/api/oauth/mcp/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(state), nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	f.x.d.mcpOAuthCallback(rec, req)
	return rec
}

func (f *oauthBindingFixture) exchanged() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.codes...)
}

func (f *oauthBindingFixture) status(t *testing.T, who map[string]string) string {
	t.Helper()
	_, out := f.x.do(t, "GET", "/v1/agents/shop/connectors", who, "")
	data, _ := out["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("connectors: %v", out)
	}
	s, _ := data[0].(map[string]any)["status"].(string)
	return s
}

func TestOAuthCallback_AVictimWhoOpensSomeoneElsesLinkGivesThemNothing(t *testing.T) {
	f := newOAuthBindingFixture(t)
	state, _ := f.connect(t, f.mallory, `{}`)
	rec := f.callback("victim-code", state)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not started in this browser") {
		t.Fatalf("a callback with no cookie and no return_url must be refused: %d %s", rec.Code, rec.Body.String())
	}
	if got := f.exchanged(); len(got) != 0 {
		t.Fatalf("the victim's code reached the provider: %v", got)
	}
	if s := f.status(t, f.mallory); s != "disconnected" {
		t.Fatalf("mallory's connector is %s with the victim's code", s)
	}
	wrong := &http.Cookie{Name: mcpOAuthCookieName(state), Value: "forged"}
	if rec := f.callback("victim-code", state, wrong); rec.Code != http.StatusBadRequest {
		t.Fatalf("a forged cookie must be refused: %d", rec.Code)
	}
	if got := f.exchanged(); len(got) != 0 {
		t.Fatalf("a forged cookie reached the provider: %v", got)
	}
}

func TestOAuthCallback_TheBrowserThatStartedFinishesAndTwoFlowsDoNotCollide(t *testing.T) {
	f := newOAuthBindingFixture(t)
	first, firstCookies := f.connect(t, f.claire, `{}`)
	second, secondCookies := f.connect(t, f.claire, `{}`)
	browser := append(firstCookies, secondCookies...)
	if rec := f.callback("code-1", first, browser...); rec.Code != http.StatusOK {
		t.Fatalf("the browser that started the first flow: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.callback("code-2", second, browser...); rec.Code != http.StatusOK {
		t.Fatalf("a second flow started in the same browser: %d %s", rec.Code, rec.Body.String())
	}
	if got := f.exchanged(); len(got) != 2 {
		t.Fatalf("exchanged %v, want both codes", got)
	}
	if s := f.status(t, f.claire); s != "connected" {
		t.Fatalf("claire's connector is %s", s)
	}
	if s := f.status(t, f.mallory); s != "disconnected" {
		t.Fatalf("mallory's connector is %s", s)
	}
}

func TestOAuthCallback_AServerSideClientFinishesThroughItsReturnURL(t *testing.T) {
	f := newOAuthBindingFixture(t)
	for body, want := range map[string]int{
		`{"return_url":"https://evil.example.net/back"}`:     http.StatusUnprocessableEntity,
		`{"return_url":"javascript:alert(1)"}`:               http.StatusUnprocessableEntity,
		`{"return_url":"https://user:pw@app.example.com/x"}`: http.StatusUnprocessableEntity,
		`{"return_url":"http://127.0.0.1:5173/oauth"}`:       http.StatusOK,
		`{"return_url":"http://localhost:1420/oauth"}`:       http.StatusOK,
	} {
		if rec, out := f.x.do(t, "POST", "/v1/agents/shop/connectors/crm/connect", f.claire, body); rec.Code != want {
			t.Fatalf("%s: %d %v, want %d", body, rec.Code, out, want)
		}
	}

	state, _ := f.connect(t, f.claire, `{"return_url":"https://app.example.com/connected?tab=crm"}`)
	rec := f.callback("claire-code", state)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("a flow with a return_url and no cookie goes back to the client: %d %s", rec.Code, rec.Body.String())
	}
	back, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || back.Host != "app.example.com" || back.Query().Get("tab") != "crm" || back.Query().Get("connect_state") != state || back.Query().Get("connect_code") != "claire-code" {
		t.Fatalf("return to %q", rec.Header().Get("Location"))
	}
	if got := f.exchanged(); len(got) != 0 {
		t.Fatalf("nothing is exchanged before the client finishes: %v", got)
	}
	body := `{"state":"` + state + `","code":"claire-code"}`
	if rec, out := f.x.do(t, "POST", "/v1/agents/shop/connectors/crm/complete", f.mallory, body); rec.Code != http.StatusNotFound || v1ErrCode(out) != "connect_not_found" {
		t.Fatalf("someone else finishing claire's flow: %d %v", rec.Code, out)
	}
	if s := f.status(t, f.mallory); s != "disconnected" {
		t.Fatalf("mallory's connector is %s", s)
	}
	if got := f.exchanged(); len(got) != 0 {
		t.Fatalf("a refused completion reached the provider: %v", got)
	}

	state, _ = f.connect(t, f.claire, `{"return_url":"https://app.example.com/connected"}`)
	if rec := f.callback("claire-code-2", state); rec.Code != http.StatusSeeOther {
		t.Fatalf("callback: %d", rec.Code)
	}
	for field, b := range map[string]string{"state": `{"code":"x"}`, "code": `{"state":"` + state + `"}`} {
		if rec, out := f.x.do(t, "POST", "/v1/agents/shop/connectors/crm/complete", f.claire, b); rec.Code != http.StatusUnprocessableEntity || v1ErrObj(out)["fields"].(map[string]any)[field] == nil {
			t.Fatalf("complete without %s: %d %v", field, rec.Code, out)
		}
	}
	if rec, out := f.x.do(t, "POST", "/v1/agents/shop/connectors/crm/complete", f.claire, `{"state":"`+state+`","code":"claire-code-2"}`); rec.Code != http.StatusOK || out["status"] != "connected" {
		t.Fatalf("claire finishing her own flow: %d %v", rec.Code, out)
	}
	if got := f.exchanged(); len(got) != 1 || got[0] != "claire-code-2" {
		t.Fatalf("exchanged %v", got)
	}
	if s := f.status(t, f.claire); s != "connected" {
		t.Fatalf("claire's connector is %s", s)
	}
	if rec, out := f.x.do(t, "POST", "/v1/agents/shop/connectors/crm/complete", f.claire, `{"state":"`+state+`","code":"claire-code-2"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("a flow is finished once: %d %v", rec.Code, out)
	}
}

func TestOAuthCallback_TheSameBrowserWithAReturnURLComesBackConnected(t *testing.T) {
	f := newOAuthBindingFixture(t)
	state, cookies := f.connect(t, f.claire, `{"return_url":"https://app.example.com/connected"}`)
	rec := f.callback("claire-code", state, cookies...)
	back, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusSeeOther || back.Query().Get("connect_status") != "connected" || back.Query().Get("connect_code") != "" {
		t.Fatalf("same browser with a return_url: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if s := f.status(t, f.claire); s != "connected" {
		t.Fatalf("claire's connector is %s", s)
	}
}
