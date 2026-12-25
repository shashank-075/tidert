package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/idempotency"
	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

type v1Harness struct {
	*deskHarness
	api http.Handler
}

func newV1Harness(t *testing.T) *v1Harness {
	t.Helper()
	x := newDeskHarness(t)
	if err := x.d.gdb.AutoMigrate(&models.PublicPlan{}, &models.PublicUsage{}, &models.PublicSignInCode{}); err != nil {
		t.Fatal(err)
	}
	keys, err := idempotency.Open(t.TempDir(), idempotency.Options{Keep: v1IdemTTL, Stale: v1IdemStale, Rotate: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = keys.Close() })
	x.d.idempotency = keys
	r := chi.NewRouter()
	x.d.mountAPIv1(r)
	v1RateLimiter = &v1Limiter{buckets: map[string]*v1Bucket{}}
	return &v1Harness{deskHarness: x, api: r}
}

func (x *v1Harness) do(t *testing.T, method, path string, headers map[string]string, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var rdr *strings.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	} else {
		rdr = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	x.api.ServeHTTP(rec, req)
	v1RecordSample(t, method, path, rec.Code, rec.Header().Get("Content-Type"), []byte(body), rec.Body.Bytes())
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func errCodeOf(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func TestV1_EveryRefusalHasTheSameShapeAndATrace(t *testing.T) {
	x := newV1Harness(t)
	rec, out := x.do(t, "GET", "/v1/me", nil, "")
	if rec.Code != http.StatusUnauthorized || errCodeOf(out) != "unauthorized" {
		t.Fatalf("no key: %d %v", rec.Code, out)
	}
	e := out["error"].(map[string]any)
	if e["trace_id"] == "" || rec.Header().Get("X-Trace-Id") != e["trace_id"] || e["retryable"] != false {
		t.Fatalf("trace or retryable missing: %v / %s", e, rec.Header().Get("X-Trace-Id"))
	}
	rec, out = x.do(t, "GET", "/v1/me", map[string]string{"X-Trace-Id": "mine-123"}, "")
	if rec.Header().Get("X-Trace-Id") != "mine-123" || out["error"].(map[string]any)["trace_id"] != "mine-123" {
		t.Fatalf("the caller's trace id was not kept")
	}
	rec, _ = x.do(t, "GET", "/v1/me", map[string]string{"X-Trace-Id": "bad\nheader injection"}, "")
	if !strings.HasPrefix(rec.Header().Get("X-Trace-Id"), "tr_") {
		t.Fatalf("an unsafe trace id was echoed: %q", rec.Header().Get("X-Trace-Id"))
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("API answers may be cached")
	}
	rec, out = x.do(t, "GET", "/v1/nope", map[string]string{"Authorization": "Bearer sk_x"}, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("an unknown path answered before the key was checked: %d %v", rec.Code, out)
	}
}

func TestV1_KeysAreCheckedAndSecretKeysStayOnServers(t *testing.T) {
	x := newV1Harness(t)
	_, sk, pk := x.project(t, `{"enabled":true}`)
	for _, tok := range []string{pk, "eut_abc", "sk_forged", "dk_" + strings.Repeat("x", 10)} {
		if tok == "dk_xxxxxxxxxx" {
			continue
		}
		rec, out := x.do(t, "GET", "/v1/me", map[string]string{"Authorization": "Bearer " + tok}, "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s was accepted: %d %v", tok[:3], rec.Code, out)
		}
	}
	rec, out := x.do(t, "GET", "/v1/me", map[string]string{"Authorization": "Bearer " + sk, "Origin": "https://evil.example"}, "")
	if rec.Code != http.StatusForbidden || errCodeOf(out) != "server_only" {
		t.Fatalf("a secret key worked from a browser: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "GET", "/v1/me", map[string]string{"Authorization": "Bearer " + sk}, "")
	if rec.Code != http.StatusOK || out["kind"] != "project" {
		t.Fatalf("me: %d %v", rec.Code, out)
	}
}

func TestV1_ActingForAUserCreatesThemOnlyOnWrites(t *testing.T) {
	x := newV1Harness(t)
	_, sk, _ := x.project(t, `{"enabled":true}`)
	auth := map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "cust-1"}
	rec, out := x.do(t, "GET", "/v1/me", auth, "")
	if rec.Code != http.StatusNotFound || errCodeOf(out) != "user_not_found" {
		t.Fatalf("a read created a user: %d %v", rec.Code, out)
	}
	bad := map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "../../etc"}
	if rec, out := x.do(t, "GET", "/v1/me", bad, ""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a malformed user id passed: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "PUT", "/v1/users/cust-1", auth, `{}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("the user header was taken on /v1/users: %d %v", rec.Code, out)
	}
}

func TestV1_UsersOfOneProjectAreInvisibleToAnother(t *testing.T) {
	x := newV1Harness(t)
	_, skA, _ := x.project(t, `{"enabled":true}`)
	_, skB, _ := x.project(t, `{"enabled":true}`)
	a := map[string]string{"Authorization": "Bearer " + skA}
	b := map[string]string{"Authorization": "Bearer " + skB}

	rec, out := x.do(t, "PUT", "/v1/users/cust-1", a, `{"email":"c@example.com","name":"Camille"}`)
	if rec.Code != http.StatusCreated || out["created"] != true || out["email"] != "c@example.com" {
		t.Fatalf("create: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "PUT", "/v1/users/cust-1", a, `{"name":"Camille D."}`)
	if rec.Code != http.StatusOK || out["name"] != "Camille D." || out["email"] != "c@example.com" || out["created"] != nil {
		t.Fatalf("update: %d %v", rec.Code, out)
	}
	if rec, _ := x.do(t, "GET", "/v1/users/cust-1", b, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("project B read project A's user: %d", rec.Code)
	}
	if rec, out := x.do(t, "POST", "/v1/users/cust-1/sign-out", b, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("project B signed out project A's user: %d %v", rec.Code, out)
	}
	_, out = x.do(t, "GET", "/v1/users", b, "")
	if data := out["data"].([]any); len(data) != 0 {
		t.Fatalf("project B lists project A's users: %v", data)
	}
	if rec, _ := x.do(t, "PUT", "/v1/users/cust-2", a, `{"email":"not-an-email"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a bad e-mail was kept: %d", rec.Code)
	}
	if rec, out := x.do(t, "PUT", "/v1/users/cust-3", a, `{"emial":"typo@example.com"}`); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(out["error"].(map[string]any)["message"].(string), "emial") {
		t.Fatalf("an unknown field was ignored: %d %v", rec.Code, out)
	}
	if _, out := x.do(t, "PUT", "/v1/users/cust-3", a, `{"emial":"typo@example.com"}`); fieldsOf(out)["emial"] != "unknown field" {
		t.Fatalf("an unknown field must be named in error.fields so a client can show it: %v", out)
	}
	if rec, out := x.do(t, "PUT", "/v1/users/cust-3", a, `{"name":42}`); rec.Code != http.StatusUnprocessableEntity || fieldsOf(out)["name"] != "must be a string" {
		t.Fatalf("a field of the wrong type must be named in error.fields: %d %v", rec.Code, out)
	}
}

func fieldsOf(out map[string]any) map[string]any {
	e, _ := out["error"].(map[string]any)
	f, _ := e["fields"].(map[string]any)
	return f
}

func TestV1_UsersPageAndSignOut(t *testing.T) {
	x := newV1Harness(t)
	id, sk, _ := x.project(t, `{"enabled":true}`)
	a := map[string]string{"Authorization": "Bearer " + sk}
	for _, u := range []string{"u1", "u2", "u3"} {
		if rec, out := x.do(t, "PUT", "/v1/users/"+u, a, `{}`); rec.Code != http.StatusCreated {
			t.Fatalf("%s: %d %v", u, rec.Code, out)
		}
		time.Sleep(2 * time.Millisecond)
	}
	_, out := x.do(t, "GET", "/v1/users?limit=2", a, "")
	if len(out["data"].([]any)) != 2 || out["next_cursor"] == nil {
		t.Fatalf("page 1: %v", out)
	}
	_, out = x.do(t, "GET", "/v1/users?limit=2&cursor="+out["next_cursor"].(string), a, "")
	if d := out["data"].([]any); len(d) != 1 || d[0].(map[string]any)["id"] != "u3" || out["next_cursor"] != nil {
		t.Fatalf("page 2: %v", out)
	}
	var before models.PublicEndUser
	x.d.gdb.First(&before, "project_id = ? AND external_id = ?", id, "u1")
	if rec, _ := x.do(t, "POST", "/v1/users/u1/sign-out", a, ""); rec.Code != http.StatusOK {
		t.Fatalf("sign-out: %d", rec.Code)
	}
	var after models.PublicEndUser
	x.d.gdb.First(&after, "id = ?", before.ID)
	if after.TokenGen != before.TokenGen+1 {
		t.Fatal("sign-out did not end the user's tokens")
	}
}

func TestV1_DeletingAUserEndsItsAccess(t *testing.T) {
	x := newV1Harness(t)
	id, sk, _ := x.project(t, `{"enabled":true}`)
	_, skB, _ := x.project(t, `{"enabled":true}`)
	a := map[string]string{"Authorization": "Bearer " + sk}
	for i := 0; i < 12; i++ {
		if rec, out := x.do(t, "PUT", fmt.Sprintf("/v1/users/u%d", i), a, `{}`); rec.Code != http.StatusCreated {
			t.Fatalf("u%d: %d %v", i, rec.Code, out)
		}
	}
	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", id, "u0")
	x.d.gdb.Create(&models.PublicEndUserSession{ID: "s-u0", ProjectID: id, EndUserID: u.ID, Hash: "h-u0", ExpiresAt: time.Now().Add(time.Hour)})

	var revoked []string
	prev := forgetEndUserAccounts
	forgetEndUserAccounts = func(ids []string) { revoked = append(revoked, ids...) }
	t.Cleanup(func() { forgetEndUserAccounts = prev })

	if rec, _ := x.do(t, "DELETE", "/v1/users/u0", map[string]string{"Authorization": "Bearer " + skB}, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("another project deleted this project's user: %d", rec.Code)
	}
	if rec, out := x.do(t, "DELETE", "/v1/users/u0", a, ""); rec.Code != http.StatusOK || out["deleted"] != true {
		t.Fatalf("delete: %d %v", rec.Code, out)
	}
	if len(revoked) != 1 || revoked[0] != u.ID {
		t.Fatalf("the deleted user's connected accounts were not revoked: %v", revoked)
	}
	if _, err := publicapi.New(x.d.gdb).EndUserByID(context.Background(), id, u.ID); !errors.Is(err, publicapi.ErrNotFound) {
		t.Fatalf("the deleted user's tokens still resolve: %v", err)
	}
	var left int64
	x.d.gdb.Model(&models.PublicEndUserSession{}).Where("end_user_id = ?", u.ID).Count(&left)
	if left != 0 {
		t.Fatal("the deleted user's sign-in sessions were kept")
	}
	if rec, _ := x.do(t, "GET", "/v1/users/u0", a, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("the deleted user is still readable: %d", rec.Code)
	}
}

func TestV1_PlansAndUsage(t *testing.T) {
	x := newV1Harness(t)
	id, sk, _ := x.project(t, `{"enabled":true}`)
	owner := map[string]string{"X-User-ID": "user-a"}
	x.call(t, "PUT", "/api/published-projects/"+id+"/plans/free", owner, `{"name":"Free","limits":[{"counter":"messages","amount":5,"period":"day"}]}`)
	x.call(t, "PUT", "/api/published-projects/"+id+"/plans/pro", owner, `{"name":"Pro","features":{"pdf":true}}`)
	a := map[string]string{"Authorization": "Bearer " + sk}
	x.do(t, "PUT", "/v1/users/u1", a, `{}`)

	rec, out := x.do(t, "GET", "/v1/users/u1/usage", a, "")
	if rec.Code != http.StatusOK || out["plan"] != "free" {
		t.Fatalf("usage: %d %v", rec.Code, out)
	}
	until := time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	rec, out = x.do(t, "PUT", "/v1/users/u1/plan", a, `{"plan":"pro","until":"`+until+`"}`)
	if rec.Code != http.StatusOK || out["plan"] != "pro" || out["features"].(map[string]any)["pdf"] != true {
		t.Fatalf("move to pro: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "PUT", "/v1/users/u1/plan", a, `{"plan":"gold"}`); rec.Code != http.StatusNotFound || errCodeOf(out) != "plan_not_found" {
		t.Fatalf("unknown plan: %d %v", rec.Code, out)
	}
	if rec, _ := x.do(t, "PUT", "/v1/users/u1/plan", a, `{"plan":"pro","until":"2001-01-01T00:00:00Z"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a past date was accepted: %d", rec.Code)
	}
}

func TestV1_IdempotencyReplaysAndRefusesAnotherRequest(t *testing.T) {
	x := newV1Harness(t)
	id, sk, _ := x.project(t, `{"enabled":true}`)
	a := map[string]string{"Authorization": "Bearer " + sk, "Idempotency-Key": "k-1"}
	rec1, out1 := x.do(t, "PUT", "/v1/users/u1", a, `{"name":"A"}`)
	rec2, out2 := x.do(t, "PUT", "/v1/users/u1", a, `{"name":"A"}`)
	if rec1.Code != http.StatusCreated || rec2.Code != http.StatusCreated || rec2.Header().Get("Idempotent-Replayed") != "true" || out1["created_at"] != out2["created_at"] {
		t.Fatalf("not replayed: %d %d %v", rec1.Code, rec2.Code, rec2.Header())
	}
	rec3, out3 := x.do(t, "PUT", "/v1/users/u1", a, `{"name":"B"}`)
	if rec3.Code != http.StatusUnprocessableEntity || errCodeOf(out3) != "idempotency_key_reused" {
		t.Fatalf("a different request reused the key: %d %v", rec3.Code, out3)
	}
	var n int64
	x.d.gdb.Model(&models.PublicEndUser{}).Where("project_id = ? AND name = ?", id, "B").Count(&n)
	if n != 0 {
		t.Fatal("the refused request still acted")
	}
	_, sk2, _ := x.project(t, `{"enabled":true}`)
	other := map[string]string{"Authorization": "Bearer " + sk2, "Idempotency-Key": "k-1"}
	if rec, _ := x.do(t, "PUT", "/v1/users/u1", other, `{"name":"A"}`); rec.Code != http.StatusCreated || rec.Header().Get("Idempotent-Replayed") != "" {
		t.Fatalf("another project got this project's answer: %d", rec.Code)
	}
	bad := map[string]string{"Authorization": "Bearer " + sk, "Idempotency-Key": strings.Repeat("x", 300)}
	if rec, _ := x.do(t, "PUT", "/v1/users/u9", bad, `{}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("an oversized key was accepted: %d", rec.Code)
	}
}

func TestOpenIdempotency_TakesOverTheKeysOfTheFormerTable(t *testing.T) {
	x := newV1Harness(t)
	x.d.cfg.Sessions.Root = t.TempDir()
	if err := x.d.gdb.Exec("CREATE TABLE api_idempotency (scope text, key text, request_hash text, status integer, body blob, created_at datetime, PRIMARY KEY (scope, key))").Error; err != nil {
		t.Fatal(err)
	}
	add := func(key string, age time.Duration) {
		if err := x.d.gdb.Exec("INSERT INTO api_idempotency VALUES (?, ?, ?, ?, ?, ?)", "s", key, "h", 201, []byte("first"), time.Now().UTC().Add(-age)).Error; err != nil {
			t.Fatal(err)
		}
	}
	add("recent", time.Hour)
	add("old", 25*time.Hour)
	if err := x.d.openIdempotency(); err != nil {
		t.Fatal(err)
	}
	if st, a, err := x.d.idempotency.Begin("s", "recent", "h"); err != nil || st != idempotency.Replay || a.Status != 201 || string(a.Body) != "first" {
		t.Fatalf("a key given before the update: %v %+v %v", st, a, err)
	}
	if st, _, err := x.d.idempotency.Begin("s", "old", "h"); err != nil || st != idempotency.Started {
		t.Fatalf("a key older than a day: %v %v", st, err)
	}
	if err := x.d.idempotency.Close(); err != nil {
		t.Fatal(err)
	}
	if err := x.d.openIdempotency(); err != nil {
		t.Fatalf("the next start, without the table: %v", err)
	}
	_ = x.d.idempotency.Close()
}

func TestV1_IdempotencyLetsOneOfTwoConcurrentRequestsRun(t *testing.T) {
	x := newV1Harness(t)
	_, sk, _ := x.project(t, `{"enabled":true}`)
	var runs atomic.Int32
	r := chi.NewRouter()
	r.Use(x.d.v1Entry, x.d.v1Auth, x.d.v1Limit, x.d.v1Idempotency)
	release := make(chan struct{})
	r.Post("/v1/slow", func(w http.ResponseWriter, r *http.Request) {
		runs.Add(1)
		<-release
		v1OK(w, http.StatusOK, map[string]any{"ok": true})
	})
	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/slow", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+sk)
		req.Header.Set("Idempotency-Key", "same")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	first := make(chan *httptest.ResponseRecorder)
	go func() { first <- send() }()
	for runs.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	if rec := send(); rec.Code != http.StatusConflict {
		t.Fatalf("a second copy ran during the first: %d", rec.Code)
	}
	close(release)
	if rec := <-first; rec.Code != http.StatusOK {
		t.Fatalf("first: %d", rec.Code)
	}
	if rec := send(); rec.Header().Get("Idempotent-Replayed") != "true" || runs.Load() != 1 {
		t.Fatalf("the retry ran again: runs=%d", runs.Load())
	}
}

func TestV1_RateLimitRefillsAndSaysWhen(t *testing.T) {
	l := &v1Limiter{buckets: map[string]*v1Bucket{}}
	now := time.Now()
	for i := 0; i < 3; i++ {
		if ok, _, _ := l.take("k", 3, now); !ok {
			t.Fatalf("request %d refused", i)
		}
	}
	ok, left, wait := l.take("k", 3, now)
	if ok || left != 0 || wait < 1 {
		t.Fatalf("over the limit: ok=%v left=%d wait=%d", ok, left, wait)
	}
	if ok, _, _ := l.take("other", 3, now); !ok {
		t.Fatal("one key's limit hit another key")
	}
	if ok, _, _ := l.take("k", 3, now.Add(21*time.Second)); !ok {
		t.Fatal("the bucket did not refill")
	}
}

func TestV1_BodiesAreStrictAndBounded(t *testing.T) {
	x := newV1Harness(t)
	_, sk, _ := x.project(t, `{"enabled":true}`)
	a := map[string]string{"Authorization": "Bearer " + sk}
	if rec, _ := x.do(t, "PUT", "/v1/users/u1", a, `{"name":"A"}{"name":"B"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("two JSON values were accepted: %d", rec.Code)
	}
	big := `{"name":"` + strings.Repeat("a", v1MaxBody) + `"}`
	if rec, out := x.do(t, "PUT", "/v1/users/u1", a, big); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("an oversized body was read: %d %v", rec.Code, out)
	}
	if rec, _ := x.do(t, "PUT", "/v1/users/u1", a, `{"name":"`+strings.Repeat("a", 201)+`"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a long name was kept: %d", rec.Code)
	}
}

func TestV1_ConversationsBelongToAUser(t *testing.T) {
	x := newV1Harness(t)
	_, sk, _ := x.project(t, `{"enabled":true}`)
	a := map[string]string{"Authorization": "Bearer " + sk}
	rec, out := x.do(t, "POST", "/v1/conversations", a, `{"agent":"support"}`)
	if rec.Code != http.StatusUnprocessableEntity || errCodeOf(out) != "user_required" {
		t.Fatalf("a conversation without a user: %d %v", rec.Code, out)
	}
	u := map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "cust-1"}
	rec, out = x.do(t, "POST", "/v1/conversations", u, `{"agent":"not-exposed"}`)
	if rec.Code != http.StatusNotFound || errCodeOf(out) != "agent_not_found" {
		t.Fatalf("an agent the project does not expose: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "GET", "/v1/conversations/../../etc", u, "")
	if rec.Code == http.StatusOK {
		t.Fatalf("a path id was accepted: %d %v", rec.Code, out)
	}
	if rec, _ := x.do(t, "POST", "/v1/conversations", u, `{"agent":"support","wait":500}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("an unbounded wait was accepted: %d", rec.Code)
	}
}

// The creator's server opens its app signed in as one of its users: a one-time
// ticket, redeemed once by the app on an allowed site, into a lasting session.
func TestV1_LaunchOpensTheAppAsTheSitesOwnUser(t *testing.T) {
	x := newV1Harness(t)
	if err := x.d.gdb.AutoMigrate(&models.PublicSignInCode{}); err != nil {
		t.Fatal(err)
	}
	_, oneSK, _ := x.project(t, `{"enabled":true,"origins":["https://kora-1.example"]}`)
	if rec, out := x.do(t, "POST", "/v1/users/cust-1/launch", map[string]string{"Authorization": "Bearer " + oneSK}, `{}`); rec.Code != http.StatusCreated || !strings.HasPrefix(out["url"].(string), "https://kora-1.example/#signin=") {
		t.Fatalf("a project with one site opens it: %d %v", rec.Code, out)
	}

	id, sk, pk := x.project(t, `{"enabled":true,"origins":["https://kora-1.example","https://app.example"]}`)
	a := map[string]string{"Authorization": "Bearer " + sk}

	rec, out := x.do(t, "POST", "/v1/users/cust-9/launch", a, `{"name":"Aïcha Koné","email":"aicha@example.com"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("launch: %d %v", rec.Code, out)
	}
	frag, _ := out["fragment"].(string)
	link, _ := out["url"].(string)
	if !strings.HasPrefix(frag, "#signin=") || link != "" {
		t.Fatalf("with two sites the caller names one, nothing is guessed: %v", out)
	}
	if u := out["user"].(map[string]any); u["created"] != true || u["name"] != "Aïcha Koné" {
		t.Fatalf("user: %v", u)
	}
	ticket := strings.TrimPrefix(frag, "#signin=")
	redeem := func(origin string) (int, string) {
		return x.call(t, "POST", "/api/public/projects/auth/ticket", map[string]string{"X-Runtime-Key": pk, "Origin": origin}, `{"ticket":"`+ticket+`"}`)
	}
	if code, _ := redeem("https://evil.example"); code != http.StatusForbidden {
		t.Fatalf("a site the project does not allow redeemed the ticket: %d", code)
	}
	code, body := redeem("https://kora-1.example")
	if code != http.StatusOK || !strings.Contains(body, `"refresh_token":"eur_`) || !strings.Contains(body, `"token":"eut_`) {
		t.Fatalf("redeem: %d %s", code, body)
	}
	if code, _ := redeem("https://kora-1.example"); code != http.StatusUnauthorized {
		t.Fatalf("a ticket was redeemed twice: %d", code)
	}

	if rec, out := x.do(t, "POST", "/v1/users/cust-9/launch", a, `{"app_url":"https://app.example/chat?x=1#old"}`); rec.Code != http.StatusCreated || !strings.HasPrefix(out["url"].(string), "https://app.example/chat?x=1#signin=") {
		t.Fatalf("an allowed site of the creator's choice: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "POST", "/v1/users/cust-9/launch", a, `{"app_url":"https://evil.example/"}`); rec.Code != http.StatusUnprocessableEntity || errCodeOf(out) != "app_url_not_allowed" {
		t.Fatalf("the app was opened on a site the project does not allow: %d %v", rec.Code, out)
	}

	// A user who signed up by themselves can never be opened by the creator's server.
	x.d.gdb.Create(&models.PublicEndUser{ID: "managed1", ProjectID: id, ExternalID: "self-made", Kind: "managed", CreatedAt: time.Now()})
	if rec, out := x.do(t, "POST", "/v1/users/self-made/launch", a, `{}`); rec.Code != http.StatusConflict {
		t.Fatalf("the server opened a self-made account: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "PUT", "/v1/users/cust-9", a, `{"disabled":true}`); rec.Code != http.StatusOK || out["disabled"] != true {
		t.Fatalf("disabling a user must answer with the disabled user: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "POST", "/v1/users/cust-9/launch", a, `{}`); rec.Code != http.StatusForbidden || errCodeOf(out) != "user_disabled" {
		t.Fatalf("a disabled user was opened: %d %v", rec.Code, out)
	}
	if rec, _ := x.do(t, "POST", "/v1/users/cust-9/launch", map[string]string{"Authorization": "Bearer " + sk, "Origin": "https://app.example"}, `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("a launch was asked from a browser: %d", rec.Code)
	}
}

func TestV1_ClaimsAreSetOnlyByTheCreatorsServer(t *testing.T) {
	x := newV1Harness(t)
	if err := x.d.gdb.AutoMigrate(&models.PublicSignInCode{}); err != nil {
		t.Fatal(err)
	}
	_, sk, _ := x.project(t, `{"enabled":true,"origins":["https://kora-1.example"]}`)
	a := map[string]string{"Authorization": "Bearer " + sk}
	rec, out := x.do(t, "PUT", "/v1/users/cust-1", a, `{"claims":{"tier":"gold","company":"Acme"}}`)
	if rec.Code != http.StatusCreated || out["claims"].(map[string]any)["tier"] != "gold" {
		t.Fatalf("claims: %d %v", rec.Code, out)
	}
	big := `{"claims":{"x":"` + strings.Repeat("a", 1100) + `"}}`
	if rec, out := x.do(t, "PUT", "/v1/users/cust-1", a, big); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("oversized claims were kept: %d %v", rec.Code, out)
	}
	if _, out := x.do(t, "GET", "/v1/users/cust-1", a, ""); out["claims"].(map[string]any)["tier"] != "gold" {
		t.Fatalf("a refused change touched the claims: %v", out)
	}
	rec, out = x.do(t, "POST", "/v1/users/cust-2/launch", a, `{"claims":{"role":"manager"}}`)
	if rec.Code != http.StatusCreated || out["user"].(map[string]any)["claims"].(map[string]any)["role"] != "manager" {
		t.Fatalf("launch with claims: %d %v", rec.Code, out)
	}
	if _, out := x.do(t, "PUT", "/v1/users/cust-1", a, `{"claims":{}}`); len(out["claims"].(map[string]any)) != 0 {
		t.Fatalf("claims were not cleared: %v", out)
	}
}

func TestV1_AgentNamesFoldCaseAndAccents(t *testing.T) {
	for _, s := range []string{"Admin_lib", "admin_lib", "  ÂDMIN_LIB ", "Ádmin_líb"} {
		if v1Fold(s) != "admin_lib" {
			t.Errorf("%q folds to %q", s, v1Fold(s))
		}
	}
	if v1Fold("Mon   agent") != "mon agent" {
		t.Errorf("spaces: %q", v1Fold("Mon   agent"))
	}
}

func TestV1_AccountKeysCannotActForProjectUsers(t *testing.T) {
	x := newV1Harness(t)
	rec, out := x.do(t, "GET", "/v1/me", map[string]string{"Authorization": "Bearer dk_whatever", v1UserHeader: "cust-1"}, "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("an account key acted for a project user: %d %v", rec.Code, out)
	}
}

// An application chooses the model of a conversation (a benchmark, a plan with
// a cheaper model): it reaches the session as its model; a malformed id is refused.
func TestV1_AConversationRunsOnTheModelItAsksFor(t *testing.T) {
	x := newV1Harness(t)
	id, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", id).Update("agents", `["support"]`)
	var sent map[string]any
	inner := chi.NewRouter()
	inner.Post("/api/apps/support/sessions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&sent)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"session_id":"s-1"}`))
	})
	x.d.v1Handler = inner
	x.d.sessionStore = newCompactorTestBus(t)
	u := map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "cust-1"}

	rec, out := x.do(t, "POST", "/v1/conversations", u, `{"agent":"support","model":"anthropic/claude-haiku-5.5"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %v", rec.Code, out)
	}
	if sent["model"] != "anthropic/claude-haiku-5.5" {
		t.Fatalf("the session was not asked for the model: %v", sent)
	}

	sent = nil
	if rec, out := x.do(t, "POST", "/v1/conversations", u, `{"agent":"support"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create without a model: %d %v", rec.Code, out)
	}
	if _, has := sent["model"]; has {
		t.Fatalf("no model asked, yet one was sent: %v", sent)
	}

	sent = nil
	rec, out = x.do(t, "POST", "/v1/conversations", u, `{"agent":"support","model":"../../etc passwd"}`)
	if rec.Code != http.StatusUnprocessableEntity || sent != nil {
		t.Fatalf("a malformed model id was accepted: %d %v %v", rec.Code, out, sent)
	}
}

// The public API answers keys, projects and users from memory: every change an
// owner makes must still take effect on the very next call, cache warm or not.
func TestV1_AWarmCacheFollowsEveryChange(t *testing.T) {
	x := newV1Harness(t)
	id, sk, _ := x.project(t, `{"enabled":true}`)
	owner := map[string]string{"X-User-ID": "user-a"}
	_, body := x.call(t, "POST", "/api/published-projects/"+id+"/keys", owner, `{"kind":"sk"}`)
	var second struct{ Key string }
	_ = json.Unmarshal([]byte(body), &second)
	project := map[string]string{"Authorization": "Bearer " + sk}
	customer := map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "cust-1"}
	if rec, out := x.do(t, "PUT", "/v1/users/cust-1", project, `{}`); rec.Code != http.StatusCreated {
		t.Fatalf("create the user: %d %v", rec.Code, out)
	}
	for range 3 {
		if rec, out := x.do(t, "GET", "/v1/me", customer, ""); rec.Code != http.StatusOK {
			t.Fatalf("warm: %d %v", rec.Code, out)
		}
	}
	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", id, "cust-1")

	if code, body := x.call(t, "PATCH", "/api/published-projects/"+id+"/users/"+u.ID, owner, `{"disabled":true}`); code >= 300 {
		t.Fatalf("disable the user: %d %s", code, body)
	}
	if rec, out := x.do(t, "GET", "/v1/me", customer, ""); rec.Code != http.StatusForbidden || errCodeOf(out) != "user_disabled" {
		t.Fatalf("a disabled user still acted: %d %v", rec.Code, out)
	}
	if code, body := x.call(t, "PATCH", "/api/published-projects/"+id+"/users/"+u.ID, owner, `{"disabled":false}`); code >= 300 {
		t.Fatalf("enable the user: %d %s", code, body)
	}
	if rec, out := x.do(t, "GET", "/v1/me", customer, ""); rec.Code != http.StatusOK {
		t.Fatalf("an enabled user was still refused: %d %v", rec.Code, out)
	}

	var keys struct {
		Keys []struct {
			ID     string `json:"id"`
			Prefix string `json:"prefix"`
		} `json:"keys"`
	}
	_, body = x.call(t, "GET", "/api/published-projects/"+id+"/keys", owner, "")
	_ = json.Unmarshal([]byte(body), &keys)
	revoked := 0
	for _, k := range keys.Keys {
		if k.Prefix != "" && strings.HasPrefix(sk, k.Prefix) {
			if code, body := x.call(t, "DELETE", "/api/published-projects/"+id+"/keys/"+k.ID, owner, ""); code >= 300 {
				t.Fatalf("revoke: %d %s", code, body)
			}
			revoked++
		}
	}
	if revoked != 1 {
		t.Fatalf("the key to revoke was not found among %s", body)
	}
	if rec, out := x.do(t, "GET", "/v1/me", project, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a revoked key still worked: %d %v", rec.Code, out)
	}

	other := map[string]string{"Authorization": "Bearer " + second.Key}
	if rec, out := x.do(t, "GET", "/v1/me", other, ""); rec.Code != http.StatusOK {
		t.Fatalf("the project's other key: %d %v", rec.Code, out)
	}
	if code, body := x.call(t, "PATCH", "/api/published-projects/"+id, owner, `{"enabled":false}`); code != http.StatusOK {
		t.Fatalf("disable the project: %d %s", code, body)
	}
	if rec, out := x.do(t, "GET", "/v1/me", other, ""); rec.Code != http.StatusForbidden || errCodeOf(out) != "project_disabled" {
		t.Fatalf("a disabled project still answered: %d %v", rec.Code, out)
	}
}

func TestV1Approvals_ShowPathsInsideTheConversationNotTheServerLayout(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "workdirs", "shop", "eu_1", "conv-1")
	params := map[string]any{
		"path":   filepath.Join(folder, "Quotes", "q1.md"),
		"files":  []any{filepath.Join(folder, "a.txt"), "b.txt"},
		"target": "/etc/hosts",
		"count":  3,
	}
	got := paramsInFolder(params, folder).(map[string]any)
	if got["path"] != "Quotes/q1.md" {
		t.Fatalf("a file of the conversation is shown from its folder: %v", got["path"])
	}
	if files := got["files"].([]any); files[0] != "a.txt" || files[1] != "b.txt" {
		t.Fatalf("lists are shown the same way: %v", files)
	}
	if got["target"] != "/etc/hosts" || got["count"] != 3 {
		t.Fatalf("what lies outside the conversation is shown as is, so the person sees what is touched: %v", got)
	}
	if params["path"] == got["path"] {
		t.Fatal("the stored approval is left untouched")
	}
}
