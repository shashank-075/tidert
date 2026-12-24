package runtime

import (
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/schema"
)

func TestLimiterFor_FollowsTheAppsCurrentLimits(t *testing.T) {
	e := &DefaultPolicyEvaluator{}
	if lim := e.limiterFor("a1", &schema.CapabilitiesConfig{}, nil); lim != nil {
		t.Fatal("no rate_limits: no limiter")
	}
	caps := &schema.CapabilitiesConfig{RateLimits: map[string]int{"bash.run": 1}}
	lim := e.limiterFor("a1", caps, nil)
	if lim == nil {
		t.Fatal("rate_limits added on reinstall are ignored until the daemon restarts")
	}
	if lim.Check("bash", "run") != "" || lim.Check("bash", "run") == "" {
		t.Fatal("the new limit of 1 call a minute is not enforced")
	}
	if e.limiterFor("a1", caps, nil) != lim {
		t.Fatal("the same limits keep the same limiter, so its window is not reset on every call")
	}
	if e.limiterFor("a1", &schema.CapabilitiesConfig{RateLimits: map[string]int{"bash.run": 5}}, nil) == lim {
		t.Fatal("a changed limit is ignored")
	}
}
