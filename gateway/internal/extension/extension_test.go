package extension

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func withExtensions(t *testing.T, exts ...registered) {
	t.Helper()
	mu.Lock()
	saved := list
	list = exts
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		list = saved
		mu.Unlock()
	})
}

func gate(w http.ResponseWriter, r *http.Request, userID, appID, appOrigin string, allowTrial bool) (*http.Request, bool) {
	return nil, false
}

func cost(context.Context, float64) bool { return true }

func periodEnd(context.Context, string) (time.Time, bool) { return time.Time{}, false }

func TestNoExtensionLeavesEveryHookEmpty(t *testing.T) {
	withExtensions(t)
	set, err := Start(context.Background(), Host{})
	if err != nil {
		t.Fatal(err)
	}
	if set.Gate() != nil || set.Cost() != nil || set.PeriodEnd() != nil {
		t.Fatal("with no extension the request path must call nothing")
	}
	set.MountAll(Routers{Public: chi.NewRouter()})
	var none *Set
	if none.Gate() != nil || none.Cost() != nil || none.PeriodEnd() != nil {
		t.Fatal("a missing set has no hook")
	}
	none.MountAll(Routers{})
}

func TestExtensionsAddTheirHooksAndRoutesInOrder(t *testing.T) {
	var mounted []string
	withExtensions(t,
		registered{name: "a", start: func(context.Context, Host) (Features, error) {
			return Features{Gate: gate, Mount: func(Routers) { mounted = append(mounted, "a") }}, nil
		}},
		registered{name: "b", start: func(context.Context, Host) (Features, error) {
			return Features{Cost: cost, Mount: func(Routers) { mounted = append(mounted, "b") }}, nil
		}},
	)
	if got := strings.Join(Names(), ","); got != "a,b" {
		t.Fatalf("names: %s", got)
	}
	set, err := Start(context.Background(), Host{})
	if err != nil {
		t.Fatal(err)
	}
	if set.Gate() == nil || set.Cost() == nil {
		t.Fatal("the gate and the cost sink are kept")
	}
	set.MountAll(Routers{})
	if strings.Join(mounted, ",") != "a,b" {
		t.Fatalf("mounted: %v", mounted)
	}
}

func TestTwoProvidersOfTheSameHookAreRefused(t *testing.T) {
	for _, f := range []Features{{Gate: gate}, {Cost: cost}, {PeriodEnd: periodEnd}} {
		withExtensions(t,
			registered{name: "first", start: func(context.Context, Host) (Features, error) { return f, nil }},
			registered{name: "second", start: func(context.Context, Host) (Features, error) { return f, nil }},
		)
		if _, err := Start(context.Background(), Host{}); err == nil || !strings.Contains(err.Error(), "first already provides") {
			t.Fatalf("a second provider must be refused: %v", err)
		}
	}
}

func TestAFailingExtensionStopsTheStart(t *testing.T) {
	withExtensions(t, registered{name: "broken", start: func(context.Context, Host) (Features, error) {
		return Features{}, errors.New("no key")
	}})
	if _, err := Start(context.Background(), Host{}); err == nil || !strings.Contains(err.Error(), "extension broken: no key") {
		t.Fatalf("got %v", err)
	}
}
