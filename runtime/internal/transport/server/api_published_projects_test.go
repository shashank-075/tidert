package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/platform/config"
)

func newPublishedHarness(t *testing.T) http.Handler {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.PublicProject{}, &models.PublicProjectKey{}, &models.PublicEndUser{}, &models.PublicEndUserSession{}, &models.PublicUsage{}); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{gdb: db, cfg: &config.Config{PublicAPI: config.PublicAPI{Enabled: true}}}
	r := chi.NewRouter()
	r.Use(authMiddleware)
	d.mountPublishedProjects(r)
	return r
}

func pubDo(t *testing.T, h http.Handler, method, path, user, body string) (int, string) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	if user != "" {
		req.Header.Set("X-User-ID", user)
		req.Header.Set("Authorization", "Bearer jwt-"+user)
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	v1RecordSample(t, method, path, rec.Code, rec.Header().Get("Content-Type"), []byte(body), rec.Body.Bytes())
	return rec.Code, rec.Body.String()
}

func TestPublishedProjects_OwnerLifecycle(t *testing.T) {
	h := newPublishedHarness(t)
	code, body := pubDo(t, h, "POST", "/api/published-projects", "user-a", `{"name":"Accueil"}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	var p struct{ ID string }
	_ = json.Unmarshal([]byte(body), &p)
	base := "/api/published-projects/" + p.ID

	if code, body := pubDo(t, h, "PATCH", base, "user-a", `{"enabled":true,"origins":["https://app.client.fr"]}`); code != http.StatusOK || !strings.Contains(body, "https://app.client.fr") {
		t.Fatalf("update: %d %s", code, body)
	}
	if code, _ := pubDo(t, h, "PATCH", base, "user-a", `{"origins":["*"]}`); code != http.StatusBadRequest {
		t.Errorf("wildcard origin accepted: %d", code)
	}

	code, body = pubDo(t, h, "POST", base+"/keys", "user-a", `{"kind":"pk"}`)
	if code != http.StatusCreated {
		t.Fatalf("create key: %d %s", code, body)
	}
	var k struct {
		Key  string
		Info struct{ ID string }
	}
	_ = json.Unmarshal([]byte(body), &k)
	if !strings.HasPrefix(k.Key, "pk_") {
		t.Fatalf("raw key not returned: %s", body)
	}
	if code, body := pubDo(t, h, "GET", base+"/keys", "user-a", ""); code != http.StatusOK || strings.Contains(body, k.Key) || strings.Contains(body, "hash") {
		t.Errorf("key list leaks the raw key or its hash: %d %s", code, body)
	}
	if code, _ := pubDo(t, h, "DELETE", base+"/keys/"+k.Info.ID, "user-a", ""); code != http.StatusNoContent {
		t.Errorf("revoke: %d", code)
	}
	if code, body := pubDo(t, h, "GET", base+"/users", "user-a", ""); code != http.StatusOK || !strings.Contains(body, `"users":[]`) {
		t.Errorf("users: %d %s", code, body)
	}
	if code, _ := pubDo(t, h, "DELETE", base, "user-a", ""); code != http.StatusNoContent {
		t.Errorf("delete: %d", code)
	}
}

func TestPublishedProjects_OtherCreatorSeesNothing(t *testing.T) {
	h := newPublishedHarness(t)
	_, body := pubDo(t, h, "POST", "/api/published-projects", "user-a", `{"name":"A"}`)
	var p struct{ ID string }
	_ = json.Unmarshal([]byte(body), &p)
	base := "/api/published-projects/" + p.ID

	for _, c := range []struct{ method, path, body string }{
		{"GET", base, ""},
		{"PATCH", base, `{"enabled":true}`},
		{"DELETE", base, ""},
		{"GET", base + "/keys", ""},
		{"POST", base + "/keys", `{"kind":"sk"}`},
		{"GET", base + "/users", ""},
	} {
		if code, body := pubDo(t, h, c.method, c.path, "user-b", c.body); code != http.StatusNotFound {
			t.Errorf("%s %s by another creator: %d %s", c.method, c.path, code, body)
		}
	}
	if code, body := pubDo(t, h, "GET", "/api/published-projects", "user-b", ""); code != http.StatusOK || strings.Contains(body, p.ID) {
		t.Errorf("another creator lists the project: %d %s", code, body)
	}
}

func TestPublishedProjects_EndUsersCannotManage(t *testing.T) {
	h := newPublishedHarness(t)
	for _, who := range []string{"eu_0123", "preview:s1", "anonymous"} {
		if code, _ := pubDo(t, h, "POST", "/api/published-projects", who, `{"name":"X"}`); code != http.StatusForbidden {
			t.Errorf("%s created a project: %d", who, code)
		}
		if code, _ := pubDo(t, h, "GET", "/api/published-projects", who, ""); code != http.StatusForbidden {
			t.Errorf("%s listed projects: %d", who, code)
		}
	}
}

func TestPublishedProjects_CannotExposeAnUnreachableAgent(t *testing.T) {
	h := newPublishedHarness(t)
	_, body := pubDo(t, h, "POST", "/api/published-projects", "user-a", `{"name":"A"}`)
	var p struct{ ID string }
	_ = json.Unmarshal([]byte(body), &p)
	if code, body := pubDo(t, h, "PATCH", "/api/published-projects/"+p.ID, "user-a", `{"agents":["someone-elses-app"]}`); code < 400 {
		t.Errorf("exposed an agent without checking access: %d %s", code, body)
	}
}
