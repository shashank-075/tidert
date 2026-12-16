package server

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/policy"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/pkg/module"
)

// listed is what one listing of an MCP server decodes: fresh definitions every time, as over the wire.
func listed(n int, paramOfFirst string) []policy.AvailableAction {
	out := make([]policy.AvailableAction, n)
	for i := range out {
		name := fmt.Sprintf("tool_%03d", i)
		s := &tool.Spec{Name: "mcp_acme." + name, Description: strings.Repeat(name+" does one thing. ", 20), RiskLevel: tool.RiskLow,
			Params: []tool.ParamSpec{{Name: "id", Type: "string", Description: "The id"}}}
		if i == 0 {
			s.Params[0].Description = paramOfFirst
		}
		out[i] = policy.AvailableAction{Module: "mcp_acme", Action: name, Spec: s}
	}
	return out
}

func TestMCPCatalog_UsersWithTheSameToolsShareOneList(t *testing.T) {
	mc := newMCPCatalog(nil, nil, nil, nil)
	a := mc.store("app\x00a", listed(5, "The id"))
	b := mc.store("app\x00b", listed(5, "The id"))
	if a != b || len(mc.sets) != 1 {
		t.Fatalf("two users with the same tools hold %d lists, want one", len(mc.sets))
	}
	// One parameter apart is another toolset: the user must see the definition their own server gave.
	c := mc.store("app\x00c", listed(5, "The id, for this user"))
	if c == a || mc.lookupSpec("app", "c", "mcp_acme", "tool_000").Params[0].Description != "The id, for this user" {
		t.Fatal("a user was given another user's definition")
	}
	if mc.lookupSpec("app", "a", "mcp_acme", "tool_000").Params[0].Description != "The id" {
		t.Fatal("a user's definition changed with another user's listing")
	}
	if d := mc.store("other\x00a", listed(5, "The id")); d == a {
		t.Fatal("two applications must never share a list")
	}

	mc.store("app\x00c", listed(5, "The id")) // c's server now answers like everyone's
	if len(mc.sets) != 2 {
		t.Fatalf("%d lists kept, want 2: a list nobody has any more must go", len(mc.sets))
	}
	mc.invalidate("app")
	if len(mc.sets) != 1 || len(mc.users) != 1 {
		t.Fatalf("after invalidating one app: %d lists, %d users, want the other app's alone", len(mc.sets), len(mc.users))
	}
	mc.invalidate("")
	if len(mc.sets) != 0 || len(mc.users) != 0 {
		t.Fatal("invalidating everything must leave nothing")
	}
}

func TestMCPCatalog_ForgetsUsersWhoStoppedWriting(t *testing.T) {
	clock := time.Unix(1_000_000, 0)
	mc := newMCPCatalog(module.NewRegistry(), nil, nil, nil)
	mc.now = func() time.Time { return clock }
	mc.store("app\x00gone", listed(3, "gone's"))
	mc.store("app\x00active", listed(3, "shared"))
	clock = clock.Add(mcpForgetUser - time.Minute)
	mc.users["app\x00active"].refreshing = true // no server in this test: reading must not start a refresh
	mc.forApp("app", "active")
	clock = clock.Add(2 * time.Minute)
	mc.store("app\x00new", listed(3, "shared"))
	if mc.users["app\x00gone"] != nil || len(mc.sets) != 1 {
		t.Fatalf("the idle user is still there (%d lists)", len(mc.sets))
	}
	if mc.users["app\x00active"] == nil || mc.users["app\x00new"] == nil {
		t.Fatal("a user who wrote within the day was forgotten")
	}
}

// Ten thousand users of one app must not hold ten thousand copies of its tools.
func TestMCPCatalog_OneMoreUserCostsAlmostNothing(t *testing.T) {
	live := func() uint64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	mc := newMCPCatalog(nil, nil, nil, nil)
	mc.store("app\x00first", listed(300, "The id"))
	before := live()
	const users = 200
	for i := 0; i < users; i++ {
		mc.store(fmt.Sprintf("app\x00user-%d", i), listed(300, "The id"))
	}
	per := (int64(live()) - int64(before)) / users
	runtime.KeepAlive(mc)
	t.Logf("one more user: %d bytes", per)
	if per > 4096 {
		t.Fatalf("one more user of the same 300 tools costs %d bytes", per)
	}
}

func TestMCPCatalog_ConcurrentUsers(t *testing.T) {
	mc := newMCPCatalog(nil, nil, nil, nil)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			user := fmt.Sprint("u", i%8)
			for k := 0; k < 20; k++ {
				mc.store("app\x00"+user, listed(4, fmt.Sprint("v", (i+k)%3)))
				mc.spec("app\x00"+user, "mcp_acme.tool_000")
				if k%7 == 0 {
					mc.invalidate("app")
				}
			}
		}()
	}
	wg.Wait()
	mc.invalidate("app")
	if len(mc.sets) != 0 {
		t.Fatalf("%d lists left without a user", len(mc.sets))
	}
}
