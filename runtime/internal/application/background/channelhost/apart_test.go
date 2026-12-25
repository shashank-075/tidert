package channelhost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/channelstore"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// rooms is a runtime that remembers where each message went. A message with "send it" asks for an approval first.
type rooms struct {
	noMedia

	mu      sync.Mutex
	opened  int
	said    []string
	waiting map[string]bool
	cancels []string
	// fails makes the next runs fail for a moment; blocks holds them until their context ends.
	fails  int
	blocks bool
}

func (r *rooms) Open(context.Context, string, string, Person) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.opened++
	return fmt.Sprintf("room-%d", r.opened), nil
}

func (r *rooms) Run(ctx context.Context, t Turn) (Answer, error) {
	r.mu.Lock()
	room := t.Person.Conversation
	r.said = append(r.said, room+": "+t.Text)
	blocks := r.blocks
	if r.fails > 0 {
		r.fails--
		r.mu.Unlock()
		return Answer{}, channel.Temporary(time.Millisecond, "restarting")
	}
	r.waiting[room] = strings.HasPrefix(t.Text, "send it")
	asks := r.waiting[room]
	r.mu.Unlock()
	if blocks {
		<-ctx.Done()
		return Answer{}, ctx.Err()
	}
	if asks {
		return Answer{Conversation: room, Asks: []Ask{{ID: "ask-" + room, Text: "Send from " + room + "?", Options: []Option{{Label: "Yes", Decision: Decision{Approve: true}}, {Label: "No"}}}}}, nil
	}
	return Answer{Text: "answer of " + room, Conversation: room}, nil
}

func (r *rooms) Decide(_ context.Context, t Turn, ask string, d Decision) (Answer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	room := t.Person.Conversation
	if !r.waiting[room] || ask != "ask-"+room {
		return Answer{}, ErrAskClosed
	}
	r.waiting[room] = false
	return Answer{Text: fmt.Sprintf("decided in %s: %v", room, d.Approve), Conversation: room}, nil
}

func (r *rooms) Waits(_ context.Context, _ string, p Person) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.waiting[p.Conversation], nil
}

func (r *rooms) Cancel(_ context.Context, _ string, p Person) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancels = append(r.cancels, p.Conversation)
	r.waiting[p.Conversation] = false
	return nil
}

func (r *rooms) heard() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.said)
}

type apartWorld struct {
	*world
	rooms *rooms
	store *channelstore.Store
}

// newApartWorld is a chat with sam, whose own conversation is room-1.
func newApartWorld(t *testing.T) apartWorld {
	t.Helper()
	store, r := newStore(t), &rooms{waiting: map[string]bool{}}
	w := apartWorld{newWorldOf(t, r, store, NewDirectory(store), Users{Mode: UsersOpen}), r, store}
	w.post(t, "s", "e0", "sam", "hello")
	w.hears(t, "answer of room-1")
	return w
}

func (w apartWorld) hears(t *testing.T, want string) {
	t.Helper()
	if got := w.receive(t); got != "sam: "+want {
		t.Fatalf("sam received %q, want %q", got, want)
	}
}

// press is sam's touch on a button of the ask a room shows: 0 is Yes, 1 is No.
func (w apartWorld) press(t *testing.T, id, room string, button int) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"id": id, "from": "sam", "choice": Ask{ID: "ask-" + room}.buttonID(button)})
	r := httptest.NewRequest(http.MethodPost, "/channels/support", strings.NewReader(string(body)))
	r.Header.Set("X-Echo-Secret", "s")
	rec := httptest.NewRecorder()
	if w.host.ServeWebhook(rec, r, "support", ""); rec.Code != http.StatusOK {
		t.Fatalf("the button was answered %d", rec.Code)
	}
}

func (w apartWorld) link(t *testing.T) cq.Link {
	t.Helper()
	link, err := w.store.Link(context.Background(), "support", "sam")
	if err != nil || link == nil {
		t.Fatalf("the link of sam: %v %v", link, err)
	}
	return *link
}

func (w apartWorld) ask(t *testing.T, id, text string) {
	t.Helper()
	if err := w.host.Ask(context.Background(), w.link(t), AskedTurn{ID: id, Text: text, New: true}); err != nil {
		t.Fatal(err)
	}
}

const sendQuestion = "Send from room-2?"

func TestATurnInItsOwnConversationLeavesThePersonsAlone(t *testing.T) {
	t.Parallel()
	w := newApartWorld(t)
	w.ask(t, "routine-1", "check the mail")
	w.hears(t, "answer of room-2")
	w.ask(t, "routine-2", "check the mail")
	w.hears(t, "answer of room-3")
	if link := w.link(t); link.Conversation != "room-1" {
		t.Fatalf("the person was moved to %s", link.Conversation)
	}
	w.post(t, "s", "e1", "sam", "what did you find?")
	w.hears(t, "answer of room-1")
	want := []string{"room-1: hello", "room-2: check the mail", "room-3: check the mail",
		"room-1: [Sent to the person by the app since their last message]\nanswer of room-2\nanswer of room-3\n[Their message]\nwhat did you find?"}
	if got := w.rooms.heard(); !slices.Equal(got, want) {
		t.Fatalf("the rooms heard\n%q\nwant\n%q", got, want)
	}
}

func TestATurnTriedAgainStaysInItsOwnConversation(t *testing.T) {
	t.Parallel()
	w := newApartWorld(t)
	w.rooms.mu.Lock()
	w.rooms.fails = 1
	w.rooms.mu.Unlock()
	w.ask(t, "routine-1", "check the mail")
	w.hears(t, "answer of room-2")
	if got := w.rooms.heard(); len(got) != 3 || got[1] != got[2] {
		t.Fatalf("the rooms heard %q", got)
	}
}

func TestAnApprovalAskedApartIsGivenThere(t *testing.T) {
	t.Parallel()
	w := newApartWorld(t)
	w.ask(t, "routine-1", "send it")
	w.hears(t, sendQuestion)
	w.press(t, "e1", "room-2", 0)
	w.hears(t, "decided in room-2: true")
	w.post(t, "s", "e2", "sam", "thanks")
	w.hears(t, "answer of room-1")
	got := w.rooms.heard()
	if last := got[len(got)-1]; !strings.HasPrefix(last, "room-1: ") || !strings.Contains(last, "Send from room-2?\n[They wrote] Yes\ndecided in room-2: true\n") {
		t.Fatalf("the person's conversation does not know what happened: %q", last)
	}
}

func TestWordsWrittenToAnApprovalAskedApartGoThere(t *testing.T) {
	t.Parallel()
	w := newApartWorld(t)
	w.ask(t, "routine-1", "send it")
	w.hears(t, sendQuestion)
	w.post(t, "s", "e1", "sam", "shorter please")
	w.hears(t, "answer of room-2")
	w.post(t, "s", "e2", "sam", "thanks")
	w.hears(t, "answer of room-1")
	if got := w.rooms.heard(); got[2] != "room-2: shorter please" || len(got) != 4 {
		t.Fatalf("the rooms heard %q", got)
	}
}

func TestAnAskOfThePersonsConversationComesBackAfterTheOneThatCoveredIt(t *testing.T) {
	t.Parallel()
	w := newApartWorld(t)
	w.post(t, "s", "e1", "sam", "send it")
	own := strings.ReplaceAll(sendQuestion, "room-2", "room-1")
	w.hears(t, own)
	// Its turn gave up waiting: the ask stays, and holds nothing back.
	w.rooms.mu.Lock()
	w.rooms.waiting["room-1"] = false
	w.rooms.mu.Unlock()
	w.ask(t, "routine-1", "send it")
	w.hears(t, sendQuestion)
	w.rooms.mu.Lock()
	w.rooms.waiting["room-1"] = true
	w.rooms.mu.Unlock()
	w.press(t, "e2", "room-2", 1)
	w.hears(t, "decided in room-2: false")
	w.hears(t, own)
	w.press(t, "e3", "room-1", 0)
	w.hears(t, "decided in room-1: true")
}

func TestStopReachesATurnThatRunsApart(t *testing.T) {
	t.Parallel()
	w := newApartWorld(t)
	w.rooms.mu.Lock()
	w.rooms.blocks = true
	w.rooms.mu.Unlock()
	w.ask(t, "routine-1", "check the mail")
	for deadline := time.Now().Add(20 * time.Second); len(w.rooms.heard()) < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the turn did not start")
		}
	}
	w.post(t, "s", "e1", "sam", "/stop")
	w.hears(t, "Stopped.")
	w.rooms.mu.Lock()
	defer w.rooms.mu.Unlock()
	if !slices.Contains(w.rooms.cancels, "room-2") {
		t.Fatalf("stopped: %q", w.rooms.cancels)
	}
}
