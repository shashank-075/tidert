// Package extension is how optional features plug into the gateway without
// the core depending on them. The core builds, runs and passes its tests with
// no extension registered; each hook below is then nil and costs nothing on
// the request path.
package extension

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/gateway/internal/config"
	"github.com/tidert/tidert/gateway/internal/datasets"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/quota"
)

// Host is what the gateway hands to an extension when it starts.
type Host struct {
	Config   *config.Config
	DB       *db.Pool
	Quota    *quota.Engine
	Plans    *quota.Registry
	Datasets *datasets.Store
	OnClose  func(name string, stop func(context.Context) error)
}

// Routers are the route groups an extension may add routes to. Public has no
// authentication. User sits behind the same authentication and rate limits as
// /v1/chat/completions. Admin sits behind authentication and the cluster
// cache notification; RequireAdmin answers 403 and returns false unless the
// caller is an admin.
type Routers struct {
	Public       chi.Router
	User         chi.Router
	Admin        chi.Router
	RequireAdmin func(http.ResponseWriter, *http.Request) bool
}

// AccessGate decides, before quotas, whether a request is served by an
// extension. When routed is false the gateway goes on with its own quota
// check. When routed is true and next is nil, the gate has already written
// the refusal; otherwise the gateway serves next as it is.
type AccessGate func(w http.ResponseWriter, r *http.Request, userID, appID, appOrigin string, allowTrial bool) (next *http.Request, routed bool)

// CostSink receives the cost of a request once it is known. It returns true
// when the request was paid by the extension, so the gateway does not also
// count it against the user's plan.
type CostSink func(ctx context.Context, costUSD float64) bool

// PeriodEnd returns when the user's current paid period ends, and false when
// the user has none. Quota counters reset per_cycle are shown as resetting
// then.
type PeriodEnd func(ctx context.Context, userID string) (time.Time, bool)

// Mount adds routes to the gateway's route groups.
type Mount func(Routers)

// Features is what an extension adds once started. Every field is optional.
type Features struct {
	Gate      AccessGate
	Cost      CostSink
	PeriodEnd PeriodEnd
	Mount     Mount
}

// Starter starts an extension and returns what it adds.
type Starter func(ctx context.Context, h Host) (Features, error)

type registered struct {
	name  string
	start Starter
}

var (
	mu   sync.Mutex
	list []registered
)

// Register adds an extension. It is called from an init function, before the
// gateway starts.
func Register(name string, start Starter) {
	mu.Lock()
	defer mu.Unlock()
	list = append(list, registered{name: name, start: start})
}

// Names lists the registered extensions in registration order.
func Names() []string {
	mu.Lock()
	defer mu.Unlock()
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = e.name
	}
	return out
}

// Set is the union of what every started extension adds.
type Set struct {
	gate      AccessGate
	cost      CostSink
	periodEnd PeriodEnd
	mounts    []Mount
}

// Gate is the access gate of the extensions, nil when none provides one.
func (s *Set) Gate() AccessGate {
	if s == nil {
		return nil
	}
	return s.gate
}

// Cost is the cost sink of the extensions, nil when none provides one.
func (s *Set) Cost() CostSink {
	if s == nil {
		return nil
	}
	return s.cost
}

// PeriodEnd is the paid period lookup of the extensions, nil when none
// provides one.
func (s *Set) PeriodEnd() PeriodEnd {
	if s == nil {
		return nil
	}
	return s.periodEnd
}

// MountAll adds the routes of every extension.
func (s *Set) MountAll(r Routers) {
	if s == nil {
		return
	}
	for _, m := range s.mounts {
		m(r)
	}
}

// Start starts every registered extension. Two extensions may not both
// provide the same hook: the gateway calls at most one of each.
func Start(ctx context.Context, h Host) (*Set, error) {
	mu.Lock()
	exts := append([]registered(nil), list...)
	mu.Unlock()
	set := &Set{}
	var gateOwner, costOwner, periodOwner string
	for _, e := range exts {
		f, err := e.start(ctx, h)
		if err != nil {
			return nil, fmt.Errorf("extension %s: %w", e.name, err)
		}
		if f.Gate != nil {
			if set.gate != nil {
				return nil, fmt.Errorf("extension %s: %s already provides the access gate", e.name, gateOwner)
			}
			set.gate, gateOwner = f.Gate, e.name
		}
		if f.Cost != nil {
			if set.cost != nil {
				return nil, fmt.Errorf("extension %s: %s already provides the cost sink", e.name, costOwner)
			}
			set.cost, costOwner = f.Cost, e.name
		}
		if f.PeriodEnd != nil {
			if set.periodEnd != nil {
				return nil, fmt.Errorf("extension %s: %s already provides the paid period", e.name, periodOwner)
			}
			set.periodEnd, periodOwner = f.PeriodEnd, e.name
		}
		if f.Mount != nil {
			set.mounts = append(set.mounts, f.Mount)
		}
	}
	return set, nil
}
