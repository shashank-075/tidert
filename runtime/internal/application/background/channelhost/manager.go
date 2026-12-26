package channelhost

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// Wanted is an instance the apps ask for.
type Wanted struct {
	Spec   InstanceSpec
	Values map[string]any
	// Key is the project key its turns run with.
	Key string
	// Accounts says that the instance is only what its accounts share: each user of the app connects their own.
	Accounts bool
	// Err says why the instance cannot be described now; one that is open stays as it is.
	Err error
}

// Manager keeps the open instances equal to the ones the apps ask for.
type Manager struct {
	host   *Host
	people *Directory
	wanted func() ([]Wanted, error)
	every  time.Duration
	again  chan struct{}

	// project names the project whose key an instance acts with.
	project func(ctx context.Context, instance string) (string, error)

	mu     sync.RWMutex
	opened map[string]Wanted
	keys   map[string]string

	accounts *accounts
}

func NewManager(people *Directory, wanted func() ([]Wanted, error), every time.Duration) *Manager {
	return &Manager{people: people, wanted: wanted, every: every, again: make(chan struct{}, 1), opened: map[string]Wanted{}, keys: map[string]string{}}
}

// Serve gives the manager its host and its API, which takes its keys from Key.
func (m *Manager) Serve(host *Host, api *API) *Manager {
	m.host, m.project = host, api.Project
	host.wanted = func(id string) bool {
		if m.accounts != nil && m.accounts.known(id) {
			return true
		}
		m.mu.RLock()
		defer m.mu.RUnlock()
		_, ok := m.keys[id]
		return ok
	}
	return m
}

// Key is the project key of an instance.
func (m *Manager) Key(instance string) string {
	if provider := cq.Provider(instance); provider != instance {
		if m.accounts == nil || !m.accounts.known(instance) {
			return ""
		}
		instance = provider
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.keys[instance]
}

func (m *Manager) Run(ctx context.Context) {
	var hosting sync.WaitGroup
	hosting.Go(func() { m.host.Run(ctx) })
	defer hosting.Wait()
	tick := time.NewTicker(m.every)
	defer tick.Stop()
	for {
		m.reconcile(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-m.again:
		}
	}
}

// reconcile opens, reopens and closes instances. One that fails is tried again the next time, and never holds
// back the others.
func (m *Manager) reconcile(ctx context.Context) {
	log := m.host.set.Plugin.Log
	list, err := m.wanted()
	if err != nil {
		log.Warn("channel: the apps could not be read", "err", err.Error())
		return
	}
	now := map[string]Wanted{}
	for _, w := range list {
		id := w.Spec.ID
		if w.Err != nil {
			log.Warn("channel: the settings of an instance could not be read", "instance", id, "err", w.Err.Error())
			was, ok := m.opened[id]
			if !ok {
				continue
			}
			w = was
		}
		w.Spec.Instance.Shared = w.Accounts
		now[id] = w
	}
	m.mu.Lock()
	for id := range m.keys {
		if _, ok := now[id]; !ok {
			delete(m.keys, id)
		}
	}
	for id, w := range now {
		m.keys[id] = w.Key
	}
	m.mu.Unlock()

	// Before the instances they share, which take their webhooks.
	if m.accounts != nil {
		m.accounts.sync(ctx, now)
	}
	for id, was := range m.opened {
		if is, ok := now[id]; ok && reflect.DeepEqual(was.Spec, is.Spec) && reflect.DeepEqual(was.Values, is.Values) {
			m.opened[id] = is
			continue
		}
		if err := m.host.CloseInstance(ctx, id); err != nil && !errors.Is(err, channel.ErrClosed) {
			log.Warn("channel: instance not closed cleanly", "instance", id, "err", err.Error())
		}
		delete(m.opened, id)
		log.Info("channel: instance closed", "instance", id)
	}
	var opening sync.WaitGroup
	var mu sync.Mutex
	// Those to open are listed first: the ones that open write to m.opened.
	maps.DeleteFunc(now, func(id string, _ Wanted) bool { _, ok := m.opened[id]; return ok })
	for id, w := range now {
		opening.Go(func() {
			if err := m.host.Open(ctx, w.Spec, w.Values); err != nil {
				if ctx.Err() == nil {
					log.Error("channel: instance not opened", "instance", id, "channel", w.Spec.Channel, "err", err.Error())
				}
				return
			}
			log.Info("channel: instance open", "instance", id, "channel", w.Spec.Channel)
			mu.Lock()
			defer mu.Unlock()
			m.opened[id] = w
		})
	}
	opening.Wait()
}

// Refresh reads what the apps ask for now instead of at the next tick.
func (m *Manager) Refresh() {
	select {
	case m.again <- struct{}{}:
	default:
	}
}

func (m *Manager) ServeWebhook(w http.ResponseWriter, r *http.Request, instance, path string) {
	if path == connectPath && m.accounts != nil {
		if base, ok := m.accounts.base(instance); ok {
			m.serveConnect(w, r, base)
			return
		}
	}
	// The accounts that have an address of their own have it below their provider's.
	if rest, ok := strings.CutPrefix(path, accountsPath); ok && m.accounts != nil {
		name, below, _ := strings.Cut(rest, "/")
		instance, path = instance+"/"+name, below
	}
	m.host.ServeWebhook(w, r, instance, path)
}
