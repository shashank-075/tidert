package channelhost

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

func TestInstancesFollowWhatTheAppsAskFor(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	installEcho(t, root, "1.0.0")
	store := newStore(t)
	people := NewDirectory(store)
	var wanted []Wanted
	m := NewManager(people, func() ([]Wanted, error) { return wanted, nil }, time.Hour)
	host := NewHost(store, channel.Catalog{Dirs: []string{root}}, people, &fakeRuntime{}, Settings{})
	m.Serve(host, NewAPI("", m.Key))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	post := func(instance, secret string) int {
		r := httptest.NewRequest(http.MethodPost, "/channels/"+instance, strings.NewReader("{}"))
		r.Header.Set("X-Echo-Secret", secret)
		rec := httptest.NewRecorder()
		m.ServeWebhook(rec, r, instance, "")
		return rec.Code
	}
	ask := func(secret, key string, err error) Wanted {
		return Wanted{
			Spec:   InstanceSpec{ID: "support", App: "helper", Channel: "echo@1"},
			Values: map[string]any{"api_base": "http://127.0.0.1:1", "webhook_secret": secret}, Key: key, Err: err,
		}
	}
	// 400 is the plugin refusing an empty message after it accepted the secret.
	expect := func(when, secret string, code int, key string) {
		t.Helper()
		m.reconcile(ctx)
		if got := post("support", secret); got != code || m.Key("support") != key {
			t.Fatalf("%s: answered %d with key %q, want %d with %q", when, got, m.Key("support"), code, key)
		}
	}

	wanted = []Wanted{ask("s", "k1", errors.New("the daemon does not answer"))}
	expect("before its secrets can be read", "s", 404, "")
	wanted = []Wanted{ask("s", "k1", nil), {Spec: InstanceSpec{ID: "broken", Channel: "missing@1"}}}
	expect("asked for, beside one that cannot open", "s", 400, "k1")
	if code := post("broken", "s"); code != http.StatusServiceUnavailable {
		t.Fatalf("an instance that cannot open for now answers %d, so the platform drops its messages", code)
	}
	_, before, _ := host.instance("support")
	wanted = []Wanted{ask("s", "k1b", nil)}
	expect("with only a new project key", "s", 400, "k1b")
	if _, after, _ := host.instance("support"); after != before {
		t.Fatal("a new project key reopened the instance")
	}
	wanted = []Wanted{ask("", "", errors.New("the daemon does not answer"))}
	expect("while its secrets cannot be read", "s", 400, "k1b")
	wanted = []Wanted{ask("new", "k2", nil)}
	expect("with a new secret", "new", 400, "k2")
	expect("the old secret", "s", 401, "k2")
	wanted = nil
	expect("no longer asked for", "new", 404, "")
}
