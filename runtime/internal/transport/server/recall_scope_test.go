package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

type scopeFixture struct {
	t    *testing.T
	bus  *sessionstore.Bus
	d    *Daemon
	ctx  context.Context
	pads int
}

func newScopeFixture(t *testing.T, on bool) *scopeFixture {
	if on {
		t.Setenv("TIDE_CONTEXT_RECALL_ACROSS_SESSIONS", "on")
	} else {
		t.Setenv("TIDE_CONTEXT_RECALL_ACROSS_SESSIONS", "")
	}
	bus, paths := newCompactorTestBusWithPaths(t)
	d := &Daemon{sessionStore: bus, logger: discardLog()}
	d.recall = newRecallService(bus, paths, discardLog())
	d.followRecall()
	return &scopeFixture{t: t, bus: bus, d: d, ctx: context.Background()}
}

func (f *scopeFixture) say(sid, app, user, role, text string) {
	f.t.Helper()
	if _, err := f.bus.AppendDurable(f.ctx, sessionstore.Event{Type: sessionstore.EventUserMessage, SessionID: sid, AppID: app, UserID: user,
		Message: &sessionstore.MessagePayload{Role: role, Content: text}}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *scopeFixture) open(sid, app, user string) {
	f.t.Helper()
	f.say(sid, app, user, "user", "hello")
	if err := f.bus.SyncMetaToDisk(sid); err != nil {
		f.t.Fatal(err)
	}
}

func (f *scopeFixture) search(sid, q string) []harness.RecallHit {
	hits, _ := f.d.recall.search(sid, q, 8)
	return hits
}

func (f *scopeFixture) eventually(sid, q, want string) harness.RecallHit {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, h := range f.search(sid, q) {
			if strings.Contains(h.Text, want) {
				return h
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatalf("%s never found %q", sid, want)
	return harness.RecallHit{}
}

func (f *scopeFixture) never(sid, q, banned string) {
	f.t.Helper()
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		for _, h := range f.search(sid, q) {
			if strings.Contains(h.Text, banned) {
				f.t.Fatalf("%s found %q, which belongs to another person or another agent: %+v", sid, banned, h)
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRecallScope_ANewConversationRemembersWhatTheSameUserToldTheSameAgentBefore(t *testing.T) {
	f := newScopeFixture(t, true)
	f.open("old", "vet", "u1")
	f.say("old", "vet", "u1", "user", "My dog Pistache is allergic to chicken.")
	f.say("old", "vet", "u1", "assistant", "Noted, no chicken for Pistache.")
	if err := f.bus.SyncMetaToDisk("old"); err != nil {
		t.Fatal(err)
	}
	f.open("new", "vet", "u1")
	h := f.eventually("new", "which food is my dog allergic to", "Pistache is allergic to chicken")
	if h.Session != "old" {
		t.Fatalf("the passage must say it comes from another conversation: %+v", h)
	}
	for _, h := range f.search("new", "hello") {
		if h.Session == "new" {
			t.Fatalf("the current conversation must never come back as an earlier one: %+v", h)
		}
	}

	f.say("old", "vet", "u1", "user", "The vaccination booster is set for 14 March at the Lyon clinic.")
	f.eventually("new", "when is the vaccination booster", "14 March at the Lyon clinic")
}

func TestRecallScope_NeverCrossesToAnotherUserOrAnotherAgent(t *testing.T) {
	f := newScopeFixture(t, true)
	f.open("mine", "vet", "u1")
	f.say("mine", "vet", "u1", "user", "My home code is 4471 and my dog Pistache is allergic to chicken.")
	if err := f.bus.SyncMetaToDisk("mine"); err != nil {
		t.Fatal(err)
	}
	f.open("someone-else", "vet", "u2")
	f.open("other-agent", "shop", "u1")
	f.open("anonymous", "vet", "")
	f.open("mine-again", "vet", "u1")
	f.eventually("mine-again", "home code dog allergic", "4471")
	for _, sid := range []string{"someone-else", "other-agent", "anonymous"} {
		f.never(sid, "home code dog allergic", "4471")
	}
}

func TestRecallScope_OffByDefault(t *testing.T) {
	f := newScopeFixture(t, false)
	f.open("old", "vet", "u1")
	f.say("old", "vet", "u1", "user", "My dog Pistache is allergic to chicken.")
	if err := f.bus.SyncMetaToDisk("old"); err != nil {
		t.Fatal(err)
	}
	f.open("new", "vet", "u1")
	f.never("new", "dog allergic chicken", "Pistache")
}

func TestRecallScope_EachAppChoosesBetweenSessionAndSharedMemory(t *testing.T) {
	for _, daemonDefault := range []bool{false, true} {
		f := newScopeFixture(t, daemonDefault)
		f.d.recall.scope.memory = func(app, _ string) schema.ContextMemory {
			switch app {
			case "shared-app":
				return schema.ContextMemoryShared
			case "single-app":
				return schema.ContextMemorySession
			}
			return ""
		}
		for _, app := range []string{"shared-app", "single-app"} {
			f.open(app+"-old", app, "u1")
			f.say(app+"-old", app, "u1", "user", "My dog Pistache is allergic to chicken.")
			if err := f.bus.SyncMetaToDisk(app + "-old"); err != nil {
				t.Fatal(err)
			}
			f.open(app+"-new", app, "u1")
		}
		f.eventually("shared-app-new", "dog allergic chicken", "Pistache")
		f.never("single-app-new", "dog allergic chicken", "Pistache")
	}
}

func TestRecallScope_ADeletedConversationIsNoLongerRecalled(t *testing.T) {
	f := newScopeFixture(t, true)
	f.d.sessionPaths = f.d.recall.scope.paths
	f.open("old", "vet", "u1")
	f.say("old", "vet", "u1", "user", "My dog Pistache is allergic to chicken.")
	if err := f.bus.SyncMetaToDisk("old"); err != nil {
		t.Fatal(err)
	}
	f.open("new", "vet", "u1")
	f.eventually("new", "which food is my dog allergic to", "Pistache is allergic to chicken")

	if err := f.d.eraseSession(f.ctx, "vet", "old"); err != nil {
		t.Fatal(err)
	}
	f.never("new", "which food is my dog allergic to", "Pistache is allergic to chicken")
	f.say("new", "vet", "u1", "user", "The vaccination booster is set for 14 March.")
	f.eventually("new", "when is the vaccination booster", "14 March")
}
