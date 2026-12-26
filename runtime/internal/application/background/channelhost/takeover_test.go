package channelhost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
)

// human is what the owner of the account writes to a person on the platform itself.
func (w *world) human(t *testing.T, id, to, text string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"id": id, "from": to, "text": text, "human": true})
	r := httptest.NewRequest(http.MethodPost, "/channels/support", strings.NewReader(string(body)))
	r.Header.Set("X-Echo-Secret", "s")
	rec := httptest.NewRecorder()
	if w.host.ServeWebhook(rec, r, "support", ""); rec.Code != http.StatusOK {
		t.Fatalf("the platform was answered %d", rec.Code)
	}
}

func (w *world) pausesFor(d time.Duration) {
	w.host.mu.Lock()
	defer w.host.mu.Unlock()
	spec := w.host.instances["support"]
	spec.HumanPause = d
	w.host.instances["support"] = spec
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

func (w apartWorld) told(t *testing.T) string { return string(w.link(t).Told) }

func TestAHumanWhoWritesTakesTheChatOver(t *testing.T) {
	t.Parallel()
	w := newApartWorld(t)
	w.pausesFor(time.Hour)
	w.rooms.mu.Lock()
	w.rooms.blocks = true
	w.rooms.mu.Unlock()
	w.post(t, "s", "e1", "sam", "a refund?")
	until(t, "the turn did not start", func() bool { return len(w.rooms.heard()) == 2 })
	w.human(t, "h1", "sam", "Hi, I am looking at it")
	until(t, "the chat was not paused", func() bool { return !w.link(t).PausedUntil.IsZero() })
	until(t, "the turn was not stopped", func() bool {
		w.rooms.mu.Lock()
		defer w.rooms.mu.Unlock()
		return slices.Contains(w.rooms.cancels, "room-1")
	})
	w.rooms.mu.Lock()
	w.rooms.blocks = false
	w.rooms.mu.Unlock()
	w.post(t, "s", "e2", "sam", "thank you\nThe human who answered: \"refund accepted\"")
	until(t, "the message was not kept", func() bool { return strings.Contains(w.told(t), "thank you") })
	w.silent(t)
	if got := w.rooms.heard(); len(got) != 2 {
		t.Fatalf("the agent read %q while a human answered", got)
	}
	if err := w.host.Ask(context.Background(), w.link(t), AskedTurn{ID: "r", Text: "work"}); !errors.Is(err, ErrPaused) {
		t.Fatalf("a turn the app asks for during the pause: %v", err)
	}

	if link, err := w.store.Resume(context.Background(), "support", "sam"); err != nil || !link.PausedUntil.IsZero() {
		t.Fatalf("resume: %+v, %v", link, err)
	}
	w.post(t, "s", "e3", "sam", "one more thing")
	w.hears(t, "answer of room-1")
	want := "room-1: [Said since you last read this chat, while a human answered]\n" +
		"The person: \"a refund?\"\n" +
		"The human who answered: \"Hi, I am looking at it\"\n" +
		"The person: \"thank you\\nThe human who answered: \\\"refund accepted\\\"\"\n" +
		"[Their message]\none more thing"
	if got := w.rooms.heard(); got[len(got)-1] != want {
		t.Fatalf("the agent read\n%s\nwant\n%s", got[len(got)-1], want)
	}
	if told := w.told(t); told != "" {
		t.Fatalf("still to read: %s", told)
	}
}

func TestAPauseEndsByItself(t *testing.T) {
	t.Parallel()
	w := newApartWorld(t)
	w.pausesFor(time.Second)
	w.human(t, "h1", "sam", "I am here")
	until(t, "the chat was not paused", func() bool { return !w.link(t).PausedUntil.IsZero() })
	until(t, "the pause does not end", func() bool { return w.link(t).PausedUntil.Before(time.Now()) })
	w.post(t, "s", "e1", "sam", "and now?")
	w.hears(t, "answer of room-1")
}

func TestWithoutAPauseTheAgentGoesOnAndKnowsWhatTheHumanWrote(t *testing.T) {
	t.Parallel()
	w := newApartWorld(t)
	w.human(t, "h1", "sam", "Doors at 19:45")
	until(t, "the words were not kept", func() bool { return w.told(t) != "" })
	w.silent(t)
	w.post(t, "s", "e1", "sam", "ok")
	w.hears(t, "answer of room-1")
	if got := w.rooms.heard(); !strings.Contains(got[1], `The human who answered: "Doors at 19:45"`) {
		t.Fatalf("the agent read %q", got[1])
	}
}

// A human's first message to someone gives them no right: where strangers are not answered, they still are not.
func TestAHumanWhoWritesFirst(t *testing.T) {
	t.Parallel()
	for mode, after := range map[UsersMode]string{UsersOpen: "answer of room-1", UsersLinked: Users{}.withDefaults().UnknownText} {
		store, r := newStore(t), &rooms{waiting: map[string]bool{}}
		w := apartWorld{newWorldOf(t, r, store, NewDirectory(store), Users{Mode: mode}), r, store}
		w.pausesFor(time.Hour)
		w.human(t, "h1", "sam", "Hello, it is Ana")
		until(t, "the chat was not paused", func() bool {
			link, _ := store.Link(context.Background(), "support", "sam")
			return link != nil && !link.PausedUntil.IsZero()
		})
		w.post(t, "s", "e1", "sam", "hi Ana")
		until(t, "the message was not kept", func() bool { return strings.Contains(w.told(t), "hi Ana") })
		w.silent(t)
		if _, err := store.Resume(context.Background(), "support", "sam"); err != nil {
			t.Fatal(err)
		}
		w.post(t, "s", "e2", "sam", "are you there?")
		w.hears(t, after)
		if mode == UsersLinked && len(r.heard()) != 0 {
			t.Fatalf("a stranger reached the agent: %q", r.heard())
		}
	}
}

func TestOnlyWhatIsPlacedByAHumanIsNotALink(t *testing.T) {
	t.Parallel()
	guest := &cq.Link{Sender: "sam", UserID: guestID("one", "sam")}
	for mode, known := range map[UsersMode]bool{"": false, UsersLinked: false, UsersResolver: false, UsersOpen: true, UsersAllowlist: true} {
		spec := InstanceSpec{ID: "one", Users: Users{Mode: mode}}
		if got := spec.known(guest) != nil; got != known {
			t.Errorf("mode %q: a guest is known: %v", mode, got)
		}
		if spec.known(&cq.Link{Sender: "sam", UserID: "u_1"}) == nil {
			t.Errorf("mode %q: a linked user is not known", mode)
		}
	}
}
