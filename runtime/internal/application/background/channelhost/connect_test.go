package channelhost

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

func TestAPersonConnectsTheirAccountOnThePage(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(installEcho(t, root, "1.0.0"), channel.ManifestFile)
	manifest, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(manifest, "\naccounts: {key: webhook_secret, settings: [webhook_secret]}\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	store := newStore(t)
	provider := func(id string) Wanted {
		return Wanted{Spec: InstanceSpec{ID: id, App: "helper", Channel: "echo@1", Instance: channel.Instance{WebhookURL: "https://agents.example.com/channels/" + id}},
			Values: map[string]any{"api_base": "http://127.0.0.1:1"}, Key: "k", Accounts: true}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	people := NewDirectory(store)
	m := NewManager(people, func() ([]Wanted, error) { return []Wanted{provider("app.echo"), provider("app.other")}, nil }, time.Hour)
	m.Serve(NewHost(store, channel.Catalog{Dirs: []string{root}}, people, &fakeRuntime{}, Settings{}), NewAPI("", m.Key)).WithAccounts(store, plainSealer{})
	m.project = func(context.Context, string) (string, error) { return "p", nil }
	m.reconcile(ctx)

	call := func(method, provider, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		m.ServeWebhook(rec, httptest.NewRequest(method, "/channels/"+provider+"/connect", strings.NewReader(body)), provider, "connect")
		return rec
	}
	link := func(name string, lasts time.Duration) string {
		t.Helper()
		to, err := m.ConnectLink(ctx, "p", "app.echo", name, "user-"+name, "https://app.example.com/done?tab=2", lasts)
		if err != nil {
			t.Fatal(err)
		}
		page, ticket, ok := strings.Cut(to, "#")
		if !ok || page != "https://agents.example.com/channels/app.echo/connect" {
			t.Fatalf("the link: %s", to)
		}
		return ticket
	}
	answer := func(provider, ticket, secret string) (int, map[string]string) {
		body, _ := json.Marshal(map[string]any{"ticket": ticket, "answer": map[string]string{"webhook_secret": secret}})
		rec := call(http.MethodPost, provider, string(body))
		var said map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &said)
		return rec.Code, said
	}

	page := call(http.MethodGet, "app.echo", "")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `<input name="webhook_secret" type="password"`) {
		t.Fatalf("the page: %d %s", page.Code, page.Body)
	}
	if policy := page.Header().Get("Content-Security-Policy"); !strings.Contains(policy, "frame-ancestors 'none'") || !strings.Contains(policy, "script-src 'nonce-") {
		t.Errorf("the page may be framed or run any script: %s", policy)
	}

	ticket := link("ana", time.Minute)
	if code, _ := answer("app.other", ticket, "s-ana"); code != http.StatusForbidden {
		t.Errorf("the link of another provider: %d", code)
	}
	if code, _ := answer("app.echo", "Zm9yZ2Vk", "s-ana"); code != http.StatusForbidden {
		t.Errorf("a forged link: %d", code)
	}
	if code, _ := answer("app.echo", link("ana", -time.Second), "s-ana"); code != http.StatusForbidden {
		t.Errorf("a link that has expired: %d", code)
	}
	code, said := answer("app.echo", ticket, "s-ana")
	if code != http.StatusOK || said["return"] != "https://app.example.com/done?account=ana&status=connected&tab=2" {
		t.Fatalf("connected: %d %v", code, said)
	}
	if a, err := m.Account(ctx, "p", "app.echo", "ana"); err != nil || a.User != "user-ana" || a.Status != AccountOpen {
		t.Fatalf("the account: %+v, %v", a, err)
	}
	if code, _ := answer("app.echo", ticket, "s-thief"); code != http.StatusForbidden {
		t.Errorf("a link that has served: %d", code)
	}
	if code, said := answer("app.echo", link("ben", time.Minute), "s-ana"); code != http.StatusConflict || said["error"] != "taken" {
		t.Errorf("the account of someone else: %d %v", code, said)
	}
	if code, _ := answer("app.echo", link("ana", time.Minute), "s-ana-2"); code != http.StatusOK {
		t.Errorf("connected again with a new link: %d", code)
	}
}
