package channelhost

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

type plainSealer struct{}

func (plainSealer) Seal(b []byte) (string, error) { return base64.StdEncoding.EncodeToString(b), nil }
func (plainSealer) Open(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) }

func TestAccountsComeAndGoWithoutTouchingTheOthers(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := installEcho(t, root, "1.0.0")
	manifest, err := os.OpenFile(filepath.Join(dir, channel.ManifestFile), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manifest.WriteString("\naccounts: {key: webhook_secret, settings: [webhook_secret]}\n"); err != nil {
		t.Fatal(err)
	}
	_ = manifest.Close()

	store := newStore(t)
	wanted := []Wanted{{Spec: InstanceSpec{ID: "app.echo", App: "helper", Channel: "echo@1"}, Values: map[string]any{"api_base": "http://127.0.0.1:1"}, Key: "k", Accounts: true}}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	// Two workers of the same runtime.
	worker := func() *Manager {
		people := NewDirectory(store)
		m := NewManager(people, func() ([]Wanted, error) { return wanted, nil }, time.Hour)
		m.Serve(NewHost(store, channel.Catalog{Dirs: []string{root}}, people, &fakeRuntime{}, Settings{}), NewAPI("", m.Key)).WithAccounts(store, plainSealer{})
		m.project = func(context.Context, string) (string, error) { return "p", nil }
		m.reconcile(ctx)
		return m
	}
	one, two := worker(), worker()
	// 400 is the plugin refusing an empty message after it accepted the secret.
	expect := func(m *Manager, when, name, secret string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/channels/app.echo/accounts/"+name, strings.NewReader("{}"))
		r.Header.Set("X-Echo-Secret", secret)
		rec := httptest.NewRecorder()
		m.ServeWebhook(rec, r, "app.echo", "accounts/"+name)
		if rec.Code != want {
			t.Fatalf("%s: %s answered %d, want %d", when, name, rec.Code, want)
		}
	}
	set := func(name, user, secret string) (*AccountView, error) {
		return one.SetAccount(ctx, "p", "app.echo", name, user, map[string]any{"webhook_secret": secret})
	}

	for _, name := range []string{"ana", "ben"} {
		got, err := set(name, "user-"+name, "s-"+name)
		if err != nil || got.Status != AccountOpen || got.User != "user-"+name || got.Key != "" {
			t.Fatalf("%s: %+v, %v", name, got, err)
		}
		expect(one, "just connected", name, "s-"+name, http.StatusBadRequest)
	}
	expect(one, "with the secret of another", "ana", "s-ben", http.StatusUnauthorized)
	two.reconcile(ctx)
	expect(two, "on the other worker", "ana", "s-ana", http.StatusBadRequest)

	if _, err := set("eve", "user-eve", "s-ana"); !errors.Is(err, cq.ErrAccountTaken) {
		t.Fatalf("the account of someone else: %v", err)
	}
	expect(one, "refused", "eve", "s-ana", http.StatusNotFound)
	if _, err := one.SetAccount(ctx, "p", "app.echo", "eve", "u", map[string]any{"webhook_secret": "x", "api_base": "http://evil"}); !errors.Is(err, ErrAccountRefused) {
		t.Fatalf("a setting of the app was changed by an account: %v", err)
	}
	if _, err := one.SetAccount(ctx, "p", "app.echo", "a/b", "u", map[string]any{"webhook_secret": "x"}); !errors.Is(err, ErrAccountName) {
		t.Fatalf("a name with a slash: %v", err)
	}
	// ben's account keeps its settings when the new ones are refused.
	if _, err := set("ben", "user-ben", "s-ana"); !errors.Is(err, cq.ErrAccountTaken) {
		t.Fatal(err)
	}
	expect(one, "after a refused change", "ben", "s-ben", http.StatusBadRequest)

	list, err := one.Accounts(ctx, "p", "app.echo", "", "ana", 10)
	if err != nil || len(list) != 1 || list[0].Name != "ben" {
		t.Fatalf("after ana: %+v, %v", list, err)
	}
	if err := one.RemoveAccount(ctx, "p", "app.echo", "ana"); err != nil {
		t.Fatal(err)
	}
	if err := one.RemoveAccount(ctx, "p", "app.echo", "ana"); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("removed twice: %v", err)
	}
	two.reconcile(ctx)
	for _, m := range []*Manager{one, two} {
		expect(m, "removed", "ana", "s-ana", http.StatusNotFound)
		expect(m, "beside a removed one", "ben", "s-ben", http.StatusBadRequest)
		if m.Key("app.echo/ana") != "" || m.Key("app.echo/ben") != "k" {
			t.Fatal("the keys do not follow the accounts")
		}
	}

	// A message stored by a worker that had not yet seen the removal is not kept for ever.
	if _, err := store.Add(ctx, cq.NewItem{Direction: cq.Outbound, Instance: "app.echo/ana", Chat: "c", Key: "late", Payload: []byte("{}")}); err != nil {
		t.Fatal(err)
	}
	items, err := store.Claim(ctx, cq.Outbound, []string{"app.echo"}, 1, time.Minute)
	if err != nil || len(items) != 1 {
		t.Fatal(items, err)
	}
	one.host.handle(ctx, items[0])
	if out, err := store.Outcomes(ctx, "app.echo/ana", []string{"late"}); err != nil || len(out) != 1 || !out[0].Failed {
		t.Fatalf("the late message: %+v, %v", out, err)
	}

	if _, err := set("cleo", "user-cleo", "s-cleo"); err != nil {
		t.Fatal(err)
	}
	if err := one.ForgetUser(ctx, "p", "user-cleo"); err != nil {
		t.Fatal(err)
	}
	expect(one, "once its user is deleted", "cleo", "s-cleo", http.StatusNotFound)
	expect(one, "beside a deleted user", "ben", "s-ben", http.StatusBadRequest)

	wanted = nil
	one.reconcile(ctx)
	expect(one, "once the app is gone", "ben", "s-ben", http.StatusNotFound)
}
