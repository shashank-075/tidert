package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestMetaConnect_APageIsNeverConnectedWithoutThePermissionsItNeeds(t *testing.T) {
	h := sarahHarness(t)
	d := h.daemon
	if err := d.gdb.AutoMigrate(&models.MetaPage{}, &models.UserAppSecret{}); err != nil {
		t.Fatal(err)
	}
	perms := ""
	graph := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/oauth/access_token" && q.Get("code") != "":
			_, _ = io.WriteString(w, `{"access_token":"short"}`)
		case r.URL.Path == "/oauth/access_token":
			_, _ = io.WriteString(w, `{"access_token":"long"}`)
		case r.URL.Path == "/me/permissions":
			_, _ = io.WriteString(w, perms)
		case r.URL.Path == "/me/accounts":
			_, _ = io.WriteString(w, `{"data":[{"id":"111","name":"Maison Awa","access_token":"tok-111","instagram_business_account":{"id":"ig-9","username":"awa.maison"}}]}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/subscribed_apps"):
			_, _ = io.WriteString(w, `{"success":true}`)
		default:
			w.WriteHeader(400)
		}
	}))
	defer graph.Close()
	t.Setenv("WHATSAPP_API_BASE", graph.URL)
	t.Setenv("META_APP_ID", "1382404557415980")
	t.Setenv("META_APP_SECRET", "app-secret")
	d.cfg.Server.WebBaseURL = "https://app.example.com"
	h.mux.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		r.Post("/api/meta/connect", d.metaConnectStart)
		r.Get("/api/meta/connect/pick", d.metaConnectPick)
	})
	h.mux.Get("/api/public/meta/callback", d.metaCallback)
	connectFrom := func(sameBrowser bool) *url.URL {
		start := httptest.NewRequest("POST", "/api/meta/connect", strings.NewReader(`{"app_id":"ava","return_to":"https://app.example.com/settings"}`))
		start.Header.Set("X-User-ID", "alice")
		start.Header.Set("Content-Type", "application/json")
		started := httptest.NewRecorder()
		h.mux.ServeHTTP(started, start)
		var out struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(started.Body.Bytes(), &out)
		login, _ := url.Parse(out.URL)
		back := httptest.NewRequest("GET", "/api/public/meta/callback?code=c&state="+url.QueryEscape(login.Query().Get("state")), nil)
		if sameBrowser {
			for _, c := range started.Result().Cookies() {
				back.AddCookie(c)
			}
		}
		rec := httptest.NewRecorder()
		h.mux.ServeHTTP(rec, back)
		where, _ := url.Parse(rec.Header().Get("Location"))
		return where
	}
	connect := func() *url.URL { return connectFrom(true) }

	perms = `{"data":[{"permission":"pages_show_list","status":"granted"},{"permission":"pages_messaging","status":"declined"},{"permission":"instagram_manage_messages","status":"granted"}]}`
	if back := connect(); back.Query().Get("meta") != "no_messages" {
		t.Fatalf("without the right to answer messages the page is not connected: %s", back)
	}
	var n int64
	d.gdb.Model(&models.MetaPage{}).Where("user_id = ?", "alice").Count(&n)
	if n != 0 {
		t.Fatal("nothing is saved")
	}

	perms = `{"data":[{"permission":"pages_messaging","status":"granted"},{"permission":"instagram_manage_messages","status":"declined"}]}`
	if back := connect(); back.Query().Get("meta") != "connected_no_instagram" {
		t.Fatalf("the owner is told Instagram is not connected: %s", back)
	}
	var page models.MetaPage
	d.gdb.Where("user_id = ? AND page_id = ?", "alice", "111").First(&page)
	if page.ID == "" || page.InstagramID != "" {
		t.Fatalf("Facebook is connected, Instagram is not shown as connected: %+v", page)
	}

	d.gdb.Where("user_id = ?", "alice").Delete(&models.MetaPage{})
	back := connectFrom(false)
	if back.Query().Get("meta_pick") == "" || back.Query().Get("meta") != "" {
		t.Fatalf("a browser that did not start the login is sent to choose, never connected at once: %s", back)
	}
	d.gdb.Model(&models.MetaPage{}).Where("user_id = ?", "alice").Count(&n)
	if n != 0 {
		t.Fatal("a login finished in another browser connected a Page on its own")
	}
	if code, _ := h.do(t, "GET", "/api/meta/connect/pick?nonce="+back.Query().Get("meta_pick"), "mallory", nil); code != http.StatusNotFound {
		t.Fatalf("someone else cannot take the Page through the pick: %d", code)
	}
}
