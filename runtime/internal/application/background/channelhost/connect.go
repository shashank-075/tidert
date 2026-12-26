package channelhost

import (
	"cmp"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

const (
	connectPath     = "connect"
	connectMaxBytes = 64 << 10
	connectTimeout  = time.Minute
)

// ErrNoAddress says that people cannot reach the runtime.
var ErrNoAddress = errors.New("the runtime has no public address: set TIDE_BG_PUBLIC_URL")

//go:embed connect.html
var connectHTML string

var connectTemplate = template.Must(template.New("connect").Parse(connectHTML))

// ticket lets a person connect one account of one user, for a while. It is sealed, and travels in the part of the address
// that browsers send to no server.
type ticket struct {
	Project  string `json:"p"`
	Provider string `json:"i"`
	Name     string `json:"n"`
	User     string `json:"u"`
	Return   string `json:"r,omitempty"`
	// Revision is the one the account had: a link serves once.
	Revision string    `json:"v,omitempty"`
	Until    time.Time `json:"t"`
}

// ConnectLink is the address of the page on which a person connects the account of a user.
func (m *Manager) ConnectLink(ctx context.Context, project, provider, name, user, back string, lasts time.Duration) (string, error) {
	id, err := m.at(ctx, project, provider, name)
	if err != nil {
		return "", err
	}
	base, _ := m.accounts.base(provider)
	if base.Spec.Instance.WebhookURL == "" {
		return "", ErrNoAddress
	}
	revision, err := m.revision(ctx, id)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(ticket{Project: project, Provider: provider, Name: name, User: user, Return: back, Revision: revision, Until: time.Now().Add(lasts)})
	if err != nil {
		return "", err
	}
	sealed, err := m.accounts.sealer.Seal(raw)
	if err != nil {
		return "", err
	}
	return base.Spec.Instance.WebhookURL + "/" + connectPath + "#" + base64.RawURLEncoding.EncodeToString([]byte(sealed)), nil
}

func (m *Manager) revision(ctx context.Context, id string) (string, error) {
	a, err := m.accounts.store.Account(ctx, id)
	if err != nil || a == nil {
		return "", err
	}
	return a.Revision, nil
}

func (m *Manager) ticket(sealed, provider string) (ticket, bool) {
	var t ticket
	inner, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil {
		return t, false
	}
	raw, err := m.accounts.sealer.Open(string(inner))
	if err != nil || json.Unmarshal(raw, &t) != nil {
		return t, false
	}
	return t, t.Provider == provider && time.Now().Before(t.Until)
}

func (m *Manager) serveConnect(w http.ResponseWriter, r *http.Request, base Wanted) {
	ctx, cancel := context.WithTimeout(r.Context(), connectTimeout)
	defer cancel()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch r.Method {
	case http.MethodGet:
		m.connectPage(ctx, w, base)
	case http.MethodPost:
		m.connectAnswer(ctx, w, r, base)
	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

type connectField struct {
	Name, Label, Help string
	Secret            bool
}

func (m *Manager) connectPage(ctx context.Context, w http.ResponseWriter, base Wanted) {
	installed, err := m.host.catalog.Resolve(base.Spec.Channel)
	if err != nil || installed.Accounts == nil {
		http.Error(w, "this channel takes no accounts", http.StatusNotFound)
		return
	}
	page := channel.ConnectPage{}
	var fields []connectField
	if installed.Accounts.Connect {
		got, err := m.askConnect(ctx, base, nil)
		if err == nil && got.Page == nil {
			err = errors.New("the channel gave no page")
		}
		if err != nil {
			m.accounts.log("no page to connect an account", base.Spec.ID, err)
			http.Error(w, "accounts cannot be connected here yet", http.StatusServiceUnavailable)
			return
		}
		page = *got.Page
	} else {
		properties, _ := installed.Config["properties"].(map[string]any)
		for _, name := range installed.Accounts.Settings {
			property, _ := properties[name].(map[string]any)
			label, _ := property["title"].(string)
			help, _ := property["description"].(string)
			fields = append(fields, connectField{Name: name, Label: cmp.Or(label, name), Help: help, Secret: installed.Secret(name)})
		}
	}
	if page.Button == "" {
		page.Button = "Connect " + cmp.Or(installed.Title, installed.Name)
	}
	nonce := rand.Text()
	hosts := strings.Join(page.Hosts, " ")
	w.Header().Set("Content-Security-Policy", fmt.Sprintf("default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; script-src 'nonce-%s' %s; style-src 'unsafe-inline'; img-src data: %s; connect-src 'self' %s; frame-src %s", nonce, hosts, hosts, hosts, orNone(hosts)))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	err = connectTemplate.Execute(w, map[string]any{
		"Nonce": nonce, "Button": page.Button, "Script": template.JS(page.Script), "Fields": fields, //nolint:gosec // The script is the installed plugin's own.
	})
	if err != nil {
		m.accounts.log("the page was cut", base.Spec.ID, err)
	}
}

func orNone(hosts string) string {
	if hosts == "" {
		return "'none'"
	}
	return hosts
}

func (m *Manager) connectAnswer(ctx context.Context, w http.ResponseWriter, r *http.Request, base Wanted) {
	say := func(status int, v map[string]string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	var in struct {
		Ticket string          `json:"ticket"`
		Answer json.RawMessage `json:"answer"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, connectMaxBytes)).Decode(&in); err != nil || len(in.Answer) == 0 {
		say(http.StatusBadRequest, map[string]string{"error": "the request cannot be read"})
		return
	}
	t, ok := m.ticket(in.Ticket, base.Spec.ID)
	if !ok {
		say(http.StatusForbidden, map[string]string{"error": "expired"})
		return
	}
	revision, err := m.revision(ctx, t.Provider+"/"+t.Name)
	if err == nil && revision != t.Revision {
		say(http.StatusForbidden, map[string]string{"error": "expired"})
		return
	}
	if err == nil {
		err = m.connect(ctx, t, base, in.Answer)
	}
	switch {
	case err == nil:
		say(http.StatusOK, map[string]string{"return": withResult(t.Return, t.Name)})
	case errors.Is(err, cq.ErrAccountTaken):
		say(http.StatusConflict, map[string]string{"error": "taken"})
	case errors.Is(err, ErrAccountRefused):
		say(http.StatusUnprocessableEntity, map[string]string{"error": strings.TrimPrefix(err.Error(), ErrAccountRefused.Error()+": ")})
	default:
		m.accounts.log("account not connected", base.Spec.ID+"/"+t.Name, err)
		say(http.StatusServiceUnavailable, map[string]string{"error": "again"})
	}
}

func (m *Manager) connect(ctx context.Context, t ticket, base Wanted, answer json.RawMessage) error {
	installed, err := m.host.catalog.Resolve(base.Spec.Channel)
	if err != nil {
		return err
	}
	if installed.Accounts == nil {
		return ErrNoAccounts
	}
	settings := map[string]any{}
	if installed.Accounts.Connect {
		got, err := m.askConnect(ctx, base, answer)
		if err != nil && !channel.IsRetryable(err) {
			return fmt.Errorf("%w: %s", ErrAccountRefused, reason(err))
		}
		if err != nil {
			return err
		}
		settings = got.Settings
	} else if err := json.Unmarshal(answer, &settings); err != nil {
		return fmt.Errorf("%w: the settings cannot be read", ErrAccountRefused)
	}
	_, err = m.SetAccount(ctx, t.Project, t.Provider, t.Name, t.User, settings)
	return err
}

func (m *Manager) askConnect(ctx context.Context, base Wanted, answer json.RawMessage) (channel.ConnectResult, error) {
	var out channel.ConnectResult
	installed, err := m.host.catalog.Resolve(base.Spec.Channel)
	if err != nil {
		return out, err
	}
	config, secrets, err := installed.SplitShared(maps.Clone(base.Values))
	if err != nil {
		return out, err
	}
	err = m.host.plugin(installed.Manifest).Call(ctx, channel.MethodConnect, channel.ConnectParams{Config: config, Secrets: secrets, Answer: answer}, &out)
	return out, err
}

// withResult tells the app's page which account was connected.
func withResult(back, name string) string {
	u, err := url.Parse(back)
	if back == "" || err != nil {
		return ""
	}
	q := u.Query()
	q.Set("account", name)
	q.Set("status", "connected")
	u.RawQuery = q.Encode()
	return u.String()
}
