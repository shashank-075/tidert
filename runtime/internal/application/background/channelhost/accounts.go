package channelhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

const (
	accountsPath = "accounts/"
	accountsPage = 500
	// accountsOverlap covers the clocks of the workers and the saves that were not committed when the last look was made.
	accountsOverlap = time.Minute
	accountRetryMax = 5 * time.Minute
	maxInstanceID   = 191
	// hiddenKey precedes the hash of a key that is a secret: enough to refuse the same account twice.
	hiddenKey = "sha256:"
)

var (
	// ErrNoAccounts says that a provider does not take accounts.
	ErrNoAccounts = errors.New("this provider has no accounts: set accounts: true")
	ErrNoAccount  = errors.New("no such account")
	// ErrAccountRefused wraps what the channel or its platform said of an account.
	ErrAccountRefused = errors.New("the account was refused")
	ErrAccountName    = errors.New("an account's name is 1 to 64 letters, digits, _ or -")

	accountName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// Sealer encrypts the settings of the accounts.
type Sealer interface {
	Seal(plaintext []byte) (string, error)
	Open(sealed string) ([]byte, error)
}

// AccountView is an account without its settings.
type AccountView struct {
	Name string `json:"id"`
	User string `json:"user"`
	// Key names the account on its platform. Empty when that is a secret.
	Key    string        `json:"key,omitempty"`
	Status AccountStatus `json:"status"`
	Error  string        `json:"error,omitempty"`
}

type AccountStatus string

const (
	AccountOpen AccountStatus = "open"
	// AccountOpening is an account this worker has not opened yet.
	AccountOpening AccountStatus = "opening"
	AccountFailing AccountStatus = "failing"
)

// accounts keeps the accounts of the providers open. Its work follows what changed, not how many there are.
type accounts struct {
	m      *Manager
	store  cq.Accounts
	sealer Sealer
	locks  sync.Map // instance → *sync.Mutex: what is done to one account is done in order

	mu    sync.RWMutex
	bases map[string]*accountsBase
	all   map[string]*openAccount
	// failing are the accounts to try again.
	failing map[string]struct{}
}

// accountsBase is what the accounts of a provider share, and when they were last read.
type accountsBase struct {
	wanted Wanted
	since  time.Time
}

type openAccount struct {
	revision string
	failures int
	next     time.Time
	err      string
}

// WithAccounts lets the providers that ask for it have accounts, kept in a store.
func (m *Manager) WithAccounts(store cq.Accounts, sealer Sealer) *Manager {
	m.accounts = &accounts{m: m, store: store, sealer: sealer, bases: map[string]*accountsBase{}, all: map[string]*openAccount{}, failing: map[string]struct{}{}}
	m.host.removed = func(ctx context.Context, instance string) bool {
		if cq.Provider(instance) == instance {
			return false
		}
		a, err := store.Account(ctx, instance)
		return err == nil && a == nil
	}
	return m
}

func (s *accounts) known(instance string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.all[instance]
	return ok
}

func (s *accounts) base(provider string) (Wanted, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.bases[provider]
	if !ok {
		return Wanted{}, false
	}
	return b.wanted, true
}

func (s *accounts) lock(instance string) func() {
	l, _ := s.locks.LoadOrStore(instance, &sync.Mutex{})
	mu := l.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// sync opens, reopens and closes the accounts that changed since the last time.
func (s *accounts) sync(ctx context.Context, now map[string]Wanted) {
	var work atOnce
	s.mu.Lock()
	var gone []string
	for provider := range s.bases {
		if w, ok := now[provider]; !ok || !w.Accounts {
			delete(s.bases, provider)
			for id := range s.all {
				if cq.Provider(id) == provider {
					gone = append(gone, id)
				}
			}
		}
	}
	s.mu.Unlock()
	for _, id := range gone {
		work.run(func() { s.forget(ctx, id) })
	}
	for provider, w := range now {
		if !w.Accounts {
			continue
		}
		s.mu.Lock()
		b := s.bases[provider]
		again := b == nil || !reflect.DeepEqual(b.wanted.Spec, w.Spec) || !reflect.DeepEqual(b.wanted.Values, w.Values)
		if b == nil {
			b = &accountsBase{}
			s.bases[provider] = b
		}
		b.wanted = w
		since := b.since
		s.mu.Unlock()
		if again {
			since = time.Time{}
		}
		started := time.Now()
		if err := s.read(ctx, provider, since, func(a cq.Account) {
			work.run(func() { s.follow(ctx, a, again) })
		}); err != nil {
			s.log("the accounts could not be read", provider, err)
			// Read all of them again: what was not read may have to follow the new settings.
			started = time.Time{}
		}
		s.mu.Lock()
		if b.since = started; !started.IsZero() {
			b.since = started.Add(-accountsOverlap)
		}
		s.mu.Unlock()
	}
	s.mu.RLock()
	failing := slices.Collect(maps.Keys(s.failing))
	s.mu.RUnlock()
	for _, id := range failing {
		work.run(func() { s.retry(ctx, id) })
	}
	work.wait()
}

func (s *accounts) read(ctx context.Context, provider string, since time.Time, each func(cq.Account)) error {
	after := ""
	for {
		page, err := s.store.AccountsAfter(ctx, provider, since, after, accountsPage)
		if err != nil {
			return err
		}
		for _, a := range page {
			each(a)
		}
		if len(page) < accountsPage {
			return nil
		}
		after = page[len(page)-1].Instance
	}
}

// follow makes an account here what it is in the store. again reopens it even when it did not change.
func (s *accounts) follow(ctx context.Context, a cq.Account, again bool) {
	defer s.lock(a.Instance)()
	s.mu.RLock()
	was, open := s.all[a.Instance]
	s.mu.RUnlock()
	switch {
	case a.Removed && !open, !again && open && was.revision == a.Revision && !a.Removed:
		return
	case a.Removed:
		// The row may be older than what this worker has just saved.
		if is, err := s.store.Account(ctx, a.Instance); err != nil || is != nil {
			return
		}
		s.close(ctx, a.Instance)
	default:
		_ = s.open(ctx, a, false)
	}
}

func (s *accounts) retry(ctx context.Context, instance string) {
	s.mu.RLock()
	is, ok := s.all[instance]
	due := ok && !time.Now().Before(is.next)
	s.mu.RUnlock()
	if !due {
		return
	}
	defer s.lock(instance)()
	a, err := s.store.Account(ctx, instance)
	switch {
	case err != nil:
		s.log("the account could not be read", instance, err)
	case a == nil:
		s.close(ctx, instance)
	default:
		_ = s.open(ctx, *a, false)
	}
}

func (s *accounts) forget(ctx context.Context, instance string) {
	defer s.lock(instance)()
	s.close(ctx, instance)
}

// open serves an account. Its lock is held.
func (s *accounts) open(ctx context.Context, a cq.Account, isNew bool) error {
	base, ok := s.base(cq.Provider(a.Instance))
	if !ok {
		return ErrNoAccounts
	}
	s.mu.Lock()
	is := s.all[a.Instance]
	if is == nil {
		is = &openAccount{}
		// Known before it opens: its first message may come at once.
		s.all[a.Instance] = is
	}
	s.mu.Unlock()

	err := s.openWith(ctx, base, a, isNew)
	s.mu.Lock()
	defer s.mu.Unlock()
	is.revision = a.Revision
	if err == nil {
		is.failures, is.err = 0, ""
		delete(s.failing, a.Instance)
		return nil
	}
	is.err = reason(err)
	is.next = time.Now().Add(min(time.Second<<min(is.failures, 10), accountRetryMax))
	is.failures++
	s.failing[a.Instance] = struct{}{}
	if is.failures == 1 && ctx.Err() == nil {
		s.log("account not opened", a.Instance, err)
	}
	return err
}

func (s *accounts) openWith(ctx context.Context, base Wanted, a cq.Account, isNew bool) error {
	raw, err := s.sealer.Open(a.Sealed)
	if err != nil {
		return errors.New("its settings cannot be decrypted: the runtime's key has changed")
	}
	own := map[string]any{}
	if err := json.Unmarshal(raw, &own); err != nil {
		return errors.New("its settings cannot be read")
	}
	values := maps.Clone(base.Values)
	if values == nil {
		values = map[string]any{}
	}
	maps.Copy(values, own)
	spec := base.Spec
	spec.ID, spec.Owner = a.Instance, a.Owner
	spec.Instance.Shared, spec.Instance.Provider, spec.Instance.New = false, base.Spec.ID, isNew
	if spec.Instance.WebhookURL != "" {
		_, name, _ := strings.Cut(a.Instance, "/")
		spec.Instance.WebhookURL += "/" + accountsPath + name
	}
	return s.m.host.Open(ctx, spec, values)
}

func (s *accounts) close(ctx context.Context, instance string) {
	s.mu.Lock()
	delete(s.all, instance)
	delete(s.failing, instance)
	s.mu.Unlock()
	if err := s.m.host.CloseInstance(ctx, instance); err != nil && !errors.Is(err, channel.ErrClosed) {
		s.log("account not closed cleanly", instance, err)
	}
}

func (s *accounts) log(what, instance string, err error) {
	s.m.host.set.Plugin.Log.Warn("channel: "+what, "instance", instance, "err", err.Error())
}

// reason is what the channel said, without the name of the instance.
func reason(err error) string {
	var said *channel.Error
	if errors.As(err, &said) {
		return said.Message
	}
	return err.Error()
}

// at names an account of a project's provider.
func (m *Manager) at(ctx context.Context, project, provider, name string) (string, error) {
	if err := m.owned(ctx, project, provider); err != nil {
		return "", err
	}
	if m.accounts == nil {
		return "", ErrNoAccounts
	}
	if _, ok := m.accounts.base(provider); !ok {
		return "", ErrNoAccounts
	}
	id := provider + "/" + name
	if !accountName.MatchString(name) || len(id) > maxInstanceID {
		return "", ErrAccountName
	}
	return id, nil
}

// SetAccount connects an account of a user, or replaces its settings. The channel checks it with its platform first, and
// what was there stays when it is refused.
func (m *Manager) SetAccount(ctx context.Context, project, provider, name, user string, settings map[string]any) (*AccountView, error) {
	id, err := m.at(ctx, project, provider, name)
	if err != nil {
		return nil, err
	}
	s := m.accounts
	base, _ := s.base(provider)
	installed, err := m.host.catalog.Resolve(base.Spec.Channel)
	if err != nil {
		return nil, err
	}
	if installed.Accounts == nil {
		return nil, ErrNoAccounts
	}
	for setting := range settings {
		// The others are the app's: the address of the platform's API is one of them.
		if !slices.Contains(installed.Accounts.Settings, setting) {
			return nil, fmt.Errorf("%w: %s is not a setting of an account", ErrAccountRefused, setting)
		}
	}
	key := strings.TrimSpace(fmt.Sprint(settings[installed.Accounts.Key]))
	if settings[installed.Accounts.Key] == nil || key == "" || len(key) > maxInstanceID {
		return nil, fmt.Errorf("%w: %s is required", ErrAccountRefused, installed.Accounts.Key)
	}
	if installed.Secret(installed.Accounts.Key) {
		sum := sha256.Sum256([]byte(key))
		key = hiddenKey + hex.EncodeToString(sum[:])
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	sealed, err := s.sealer.Seal(raw)
	if err != nil {
		return nil, err
	}
	defer s.lock(id)()
	was, err := s.store.Account(ctx, id)
	if err != nil {
		return nil, err
	}
	a := cq.Account{Instance: id, Owner: user, Key: key, Sealed: sealed, Revision: uuid.NewString()}
	if err = s.open(ctx, a, true); err == nil {
		err = s.store.SaveAccount(ctx, a)
	} else if !channel.IsRetryable(err) {
		err = fmt.Errorf("%w: %s", ErrAccountRefused, reason(err))
	}
	if err != nil {
		back := context.WithoutCancel(ctx)
		if was == nil {
			s.close(back, id)
		} else {
			_ = s.open(back, *was, false)
		}
		return nil, err
	}
	return s.view(a), nil
}

func (m *Manager) RemoveAccount(ctx context.Context, project, provider, name string) error {
	id, err := m.at(ctx, project, provider, name)
	if err != nil {
		return err
	}
	defer m.accounts.lock(id)()
	removed, err := m.accounts.store.RemoveAccount(ctx, id)
	if err != nil {
		return err
	}
	m.accounts.close(ctx, id)
	if !removed {
		return ErrNoAccount
	}
	return nil
}

// removeAccountsOf forgets the accounts a user has with a provider.
func (m *Manager) removeAccountsOf(ctx context.Context, project, provider, user string) error {
	if m.accounts == nil {
		return nil
	}
	for {
		page, err := m.accounts.store.Accounts(ctx, provider, user, "", accountsPage)
		if err != nil {
			return err
		}
		for _, a := range page {
			_, name, _ := strings.Cut(a.Instance, "/")
			if err := m.RemoveAccount(ctx, project, provider, name); err != nil && !errors.Is(err, ErrNoAccount) && !errors.Is(err, ErrNoAccounts) {
				return err
			}
		}
		if len(page) < accountsPage {
			return nil
		}
	}
}

func (m *Manager) Account(ctx context.Context, project, provider, name string) (*AccountView, error) {
	id, err := m.at(ctx, project, provider, name)
	if err != nil {
		return nil, err
	}
	a, err := m.accounts.store.Account(ctx, id)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, ErrNoAccount
	}
	return m.accounts.view(*a), nil
}

// Accounts lists the accounts of a provider after a name, or those of one user.
func (m *Manager) Accounts(ctx context.Context, project, provider, user, after string, limit int) ([]AccountView, error) {
	if _, err := m.at(ctx, project, provider, "any"); err != nil {
		return nil, err
	}
	if after != "" {
		after = provider + "/" + after
	}
	page, err := m.accounts.store.Accounts(ctx, provider, user, after, limit)
	if err != nil {
		return nil, err
	}
	out := make([]AccountView, len(page))
	for i, a := range page {
		out[i] = *m.accounts.view(a)
	}
	return out, nil
}

func (s *accounts) view(a cq.Account) *AccountView {
	_, name, _ := strings.Cut(a.Instance, "/")
	v := &AccountView{Name: name, User: a.Owner, Key: a.Key, Status: AccountOpening}
	if strings.HasPrefix(v.Key, hiddenKey) {
		v.Key = ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if is, ok := s.all[a.Instance]; ok {
		switch {
		case is.failures > 0:
			v.Status, v.Error = AccountFailing, is.err
		case is.revision != "":
			v.Status = AccountOpen
		}
	}
	return v
}

// atOnce runs work on a few goroutines at a time.
type atOnce struct {
	slots chan struct{}
	wg    sync.WaitGroup
}

func (w *atOnce) run(f func()) {
	if w.slots == nil {
		w.slots = make(chan struct{}, openAtOnce)
	}
	w.slots <- struct{}{}
	w.wg.Go(func() {
		defer safego.Recover("channel.accounts")
		defer func() { <-w.slots }()
		f()
	})
}

func (w *atOnce) wait() { w.wg.Wait() }
