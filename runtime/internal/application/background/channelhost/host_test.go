package channelhost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/channelstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/channelstore/channeltestdb"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

var stores sync.Map

func newStore(t testing.TB) *channelstore.Store {
	t.Helper()
	db := channeltestdb.Open(t)
	s, err := channelstore.New(db)
	if err != nil {
		t.Fatal(err)
	}
	stores.Store(s, db)
	return s
}

// seedDone gives the chat "long" a past of n handled messages.
func seedDone(t testing.TB, s *channelstore.Store, n int) {
	t.Helper()
	db, _ := stores.Load(s)
	if err := db.(*gorm.DB).Exec(`WITH RECURSIVE k(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM k WHERE i < ?)
		INSERT INTO channel_items (direction, instance, chat, lane, key, payload, state, attempts, run_after, ended_at, claim_token)
		SELECT 'in', 'one', 'long', 'in:one:long', 'in:one:past' || i, '{}', 'done', 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, '' FROM k`, n).Error; err != nil {
		t.Fatal(err)
	}
}

type fakePeople struct{}

func (fakePeople) Identify(_ context.Context, _ InstanceSpec, ev channel.Event, _ *cq.Link) (Verdict, error) {
	if ev.Sender.ID == "stranger" {
		return Verdict{Replies: []string{"Who are you?"}}, nil
	}
	return Verdict{Person: &Person{UserID: "user-" + ev.Sender.ID}}, nil
}

func (fakePeople) KeepConversation(context.Context, InstanceSpec, string, string, Person) error {
	return nil
}

func (fakePeople) Tell(context.Context, cq.Link, string, int, ...cq.NewItem) (bool, error) {
	return false, nil
}
func (fakePeople) ClearTold(context.Context, string, string, []byte) error { return nil }
func (fakePeople) KeepLink(context.Context, cq.Link) error                 { return nil }

func (fakePeople) KeepAsk(context.Context, string, string, []byte) error { return nil }

// noMedia is a runtime that takes no file.
type noMedia struct{}

func (noMedia) Upload(context.Context, string, Person, string, string, string) (Attachment, error) {
	return Attachment{}, errors.New("no file expected")
}

func (noMedia) Transcribe(context.Context, string, string, Person, string, string, string) (string, error) {
	return "", errors.New("no voice note expected")
}

func (noMedia) Download(context.Context, string, Person, Attachment, string) error {
	return errors.New("no file expected")
}

func (noMedia) Decide(context.Context, Turn, string, Decision) (Answer, error) {
	return Answer{}, errors.New("no decision expected")
}

func (noMedia) Waits(context.Context, string, Person) (bool, error) { return true, nil }

func (noMedia) Cancel(context.Context, string, Person) error { return errors.New("no stop expected") }

type fakeRuntime struct {
	noMedia

	mu    sync.Mutex
	turns []Turn
	run   func(Turn) (string, error)
}

func (f *fakeRuntime) Open(context.Context, string, string, Person) (string, error) { return "c", nil }

func (f *fakeRuntime) Run(_ context.Context, t Turn) (Answer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.turns = append(f.turns, t)
	text, err := f.run(t)
	return Answer{Text: text}, err
}

type world struct {
	host    *Host
	runtime *fakeRuntime
	sent    chan string
	down    chan struct{}
}

func newWorld(t testing.TB, run func(Turn) (string, error)) *world {
	t.Helper()
	fake := &fakeRuntime{run: run}
	w := newWorldOn(t, fake)
	w.runtime = fake
	return w
}

func newWorldOn(t testing.TB, runtime Runtime) *world {
	t.Helper()
	return newWorldOf(t, runtime, newStore(t), fakePeople{}, Users{})
}

func newWorldOf(t testing.TB, runtime Runtime, store *channelstore.Store, people People, users Users) *world {
	t.Helper()
	w := &world{sent: make(chan string, 4096), down: make(chan struct{}, 32)}
	platform := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		select {
		case <-w.down:
			rw.WriteHeader(http.StatusServiceUnavailable)
			return
		default:
		}
		var m struct{ To, Text string }
		_ = json.NewDecoder(r.Body).Decode(&m)
		w.sent <- m.To + ": " + m.Text
		_, _ = io.WriteString(rw, `{"id":"m"}`)
	}))
	root := t.TempDir()
	installEcho(t, root, "1.0.0")
	host := NewHost(store, channel.Catalog{Dirs: []string{root}}, people, runtime, Settings{Poll: 10 * time.Millisecond, MaxAttempts: 3})
	w.host = host
	ctx, cancel := context.WithCancel(context.Background())
	if err := host.Open(ctx, InstanceSpec{ID: "support", App: "helper", Channel: "echo@1", Users: users, Texts: Texts{Failed: "sorry"}}, map[string]any{"api_base": platform.URL, "webhook_secret": "s"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { host.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; platform.Close() })
	return w
}

func (w *world) post(t testing.TB, secret, id, from, text string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"id": id, "from": from, "text": text})
	r := httptest.NewRequest(http.MethodPost, "/channels/support", strings.NewReader(string(body)))
	r.Header.Set("X-Echo-Secret", secret)
	rec := httptest.NewRecorder()
	w.host.ServeWebhook(rec, r, "support", "")
	return rec.Code
}

func (w *world) receive(t *testing.T) string {
	t.Helper()
	select {
	case m := <-w.sent:
		return m
	case <-time.After(20 * time.Second):
		t.Fatal("nothing was sent")
		return ""
	}
}

func (w *world) silent(t *testing.T) {
	t.Helper()
	select {
	case m := <-w.sent:
		t.Fatalf("sent %q", m)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestAMessageIsAnsweredOnceEvenIfThePlatformRepeatsIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(turn Turn) (string, error) { return "you said " + turn.Text, nil })
	if code := w.post(t, "forged", "e0", "sam", "hi"); code != http.StatusUnauthorized {
		t.Fatalf("forged post: %d", code)
	}
	for range 3 {
		if code := w.post(t, "s", "e1", "sam", "hi"); code != http.StatusOK {
			t.Fatalf("post: %d", code)
		}
	}
	if got := w.receive(t); got != "sam: you said hi" {
		t.Fatal(got)
	}
	w.silent(t)
	if turn := w.runtime.turns[0]; len(w.runtime.turns) != 1 || turn.App != "helper" || turn.Person.UserID != "user-sam" {
		t.Fatalf("turns: %+v", w.runtime.turns)
	}
}

func TestAnUnknownSenderNeverReachesTheAgent(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(Turn) (string, error) { return "secret", nil })
	w.post(t, "s", "e1", "stranger", "hi")
	if got := w.receive(t); got != "stranger: Who are you?" {
		t.Fatal(got)
	}
	if len(w.runtime.turns) != 0 {
		t.Fatal("a turn ran")
	}
}

func TestAnAnswerIsSentAgainWhenThePlatformIsDownWithoutASecondTurn(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(Turn) (string, error) { return "hello", nil })
	w.down <- struct{}{}
	w.post(t, "s", "e1", "sam", "hi")
	if got := w.receive(t); got != "sam: hello" {
		t.Fatal(got)
	}
	if len(w.runtime.turns) != 1 {
		t.Fatalf("%d turns", len(w.runtime.turns))
	}
}

func TestATurnThatCannotRunEndsInWordsNotSilence(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(Turn) (string, error) { return "", errors.New("the model refused") })
	w.post(t, "s", "e1", "sam", "hi")
	if got := w.receive(t); got != "sam: sorry" {
		t.Fatal(got)
	}
}

func TestATurnTriedAgainKeepsItsMessageID(t *testing.T) {
	t.Parallel()
	first := true
	w := newWorld(t, func(Turn) (string, error) {
		if first {
			first = false
			return "", channel.Temporary(time.Millisecond, "restarting")
		}
		return "ok", nil
	})
	w.post(t, "s", "e1", "sam", "hi")
	if got := w.receive(t); got != "sam: ok" {
		t.Fatal(got)
	}
	if n := w.runtime.turns; len(n) != 2 || n[0].MessageID != n[1].MessageID {
		t.Fatalf("turns: %+v", n)
	}
}

func TestAPluginCannotTouchAnotherChannelsInstance(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(Turn) (string, error) { return "", nil })
	other := w.host.answerPlugin("telegram@1.0.0")
	raw, _ := json.Marshal(channel.EventsParams{Instance: "support", Events: []channel.Event{{ID: "x", Sender: channel.Party{ID: "sam"}, Chat: channel.Chat{ID: "sam"}}}})
	for _, method := range []string{channel.MethodEvents, channel.MethodStateGet, channel.MethodStateSet} {
		if _, err := other(context.Background(), method, raw); err == nil {
			t.Errorf("%s was accepted", method)
		}
	}
}

func TestSplitTextKeepsWordsAndCharacters(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text  string
		limit int
		want  []string
	}{
		{"one two three", 0, []string{"one two three"}},
		{"one two three", 8, []string{"one two", "three"}},
		{"para one\n\npara two", 12, []string{"para one", "para two"}},
		{"🎸🎸🎸", 5, []string{"🎸🎸", "🎸"}},
		{"🎸", 1, []string{"🎸"}},
		{"  ", 5, nil},
	} {
		got := splitText(c.text, c.limit)
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%q/%d: %q", c.text, c.limit, got)
		}
	}
}

func TestAMessageThatPanicsIsGivenUpAndItsChatGoesOn(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(turn Turn) (string, error) {
		if turn.Text == "poison" {
			panic("boom")
		}
		return "fine", nil
	})
	w.post(t, "s", "e1", "sam", "poison")
	w.post(t, "s", "e2", "sam", "hi")
	if got := w.receive(t); got != "sam: sorry" {
		t.Fatal(got)
	}
	if got := w.receive(t); got != "sam: fine" {
		t.Fatal(got)
	}
}

func TestAMessageThatKeepsKillingItsWorkerIsGivenUp(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(Turn) (string, error) { return "never", nil })
	payload, _ := json.Marshal(channel.Event{ID: "e1", Sender: channel.Party{ID: "sam"}, Chat: channel.Chat{ID: "sam"}, Parts: []channel.Part{{Type: channel.PartText, Text: "hi"}}})
	// As claimed after three workers died on it.
	w.host.handle(context.Background(), cq.Item{ID: 1, Direction: cq.Inbound, Instance: "support", Chat: "sam", Payload: payload, Attempts: 4})
	if len(w.runtime.turns) != 0 {
		t.Fatal("the message ran a fourth time")
	}
}

// A message is neither lost nor charged an attempt while its account is closed, and the other accounts go on.
func TestAMessageWaitsForItsAccountToOpen(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(turn Turn) (string, error) { return turn.Instance + " heard " + turn.Text, nil })
	ctx := context.Background()
	spec, _, _ := w.host.instance("support")
	open := func(id string) {
		t.Helper()
		in := spec
		in.ID = id
		if err := w.host.Open(ctx, in, map[string]any{"api_base": spec.Instance.Config["api_base"], "webhook_secret": "s"}); err != nil {
			t.Fatal(err)
		}
	}
	store := func(instance, id string) {
		t.Helper()
		if err := w.host.store(ctx, instance, []channel.Event{{ID: id, Type: channel.EventMessage, Sender: channel.Party{ID: "sam"}, Chat: channel.Chat{ID: "sam", Kind: channel.ChatPrivate}, Parts: []channel.Part{{Type: channel.PartText, Text: id}}}}); err != nil {
			t.Fatal(err)
		}
	}
	open("inbox/ana")
	store("inbox/ben", "early")
	store("inbox/ana", "now")
	if got := w.receive(t); got != "sam: inbox/ana heard now" {
		t.Fatal(got)
	}
	// More looks than MaxAttempts allows.
	time.Sleep(5 * notOpenDelay)
	open("inbox/ben")
	if got := w.receive(t); got != "sam: inbox/ben heard early" {
		t.Fatal(got)
	}
	if err := w.host.CloseInstance(ctx, "inbox/ana"); err != nil {
		t.Fatal(err)
	}
	if got := w.host.open(cq.Inbound); !slices.Equal(got, []string{"inbox", "support"}) {
		t.Fatalf("open after one account closed: %v", got)
	}
	if err := w.host.CloseInstance(ctx, "inbox/ben"); err != nil {
		t.Fatal(err)
	}
	if got := w.host.open(cq.Inbound); !slices.Equal(got, []string{"support"}) {
		t.Fatalf("open after both closed: %v", got)
	}
}
