package channelhost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

func said(sender, text string) channel.Event {
	return channel.Event{ID: "e", Type: channel.EventMessage, Sender: channel.Party{ID: sender}, Chat: channel.Chat{ID: sender}, Parts: []channel.Part{{Type: channel.PartText, Text: text}}}
}

func start(sender, args string) channel.Event {
	ev := said(sender, "")
	ev.Type, ev.Parts, ev.Command = channel.EventCommand, nil, &channel.Command{Name: "start", Args: args}
	return ev
}

func identify(t *testing.T, d *Directory, spec InstanceSpec, ev channel.Event) (user, reply string) {
	t.Helper()
	link, err := d.links.Link(context.Background(), spec.ID, ev.Sender.ID)
	if err != nil {
		t.Fatal(err)
	}
	v, err := d.Identify(context.Background(), spec, ev, link)
	if err != nil {
		t.Fatal(err)
	}
	if v.Person != nil {
		user = v.Person.UserID
	}
	return user, strings.Join(v.Replies, "|")
}

func TestLinkingASender(t *testing.T) {
	t.Parallel()
	d := NewDirectory(newStore(t))
	spec := InstanceSpec{ID: "one", Users: Users{UnknownText: "unknown", LinkedText: "linked", BadCodeText: "bad"}}
	code := func(user string) string {
		c, err := d.NewCode(context.Background(), "one", user, nil, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	ana, ben, cleo := code("ana"), code("ben"), code("cleo")
	for _, step := range []struct {
		name        string
		ev          channel.Event
		user, reply string
	}{
		{"nobody yet", said("+33", "hello"), "", "unknown"},
		{"start without a code", start("+33", ""), "", "unknown"},
		{"a code nobody made", said("+33", "AAAAAAAAAA"), "", "bad"},
		{"the code, in lower case", said("+33", " "+strings.ToLower(ana)+" "), "", "linked"},
		{"linked", said("+33", "hello"), "ana", ""},
		{"the same code from another phone", said("+44", ana), "", "bad"},
		{"the link handled again after a crash", start("+33", ana), "", "linked"},
		{"still the same person", said("+33", "hello"), "ana", ""},
		{"linked to another user", start("+33", ben), "", "linked"},
		{"the other user", said("+33", "hello"), "ben", ""},
		{"start typed as text", said("+55", "/start "+cleo), "", "linked"},
		{"the third person", said("+55", "hello"), "cleo", ""},
	} {
		if user, reply := identify(t, d, spec, step.ev); user != step.user || reply != step.reply {
			t.Fatalf("%s: user %q, reply %q", step.name, user, reply)
		}
	}
}

func TestAllowlistAndOpen(t *testing.T) {
	t.Parallel()
	d := NewDirectory(newStore(t))
	list := InstanceSpec{ID: "list", Users: Users{Mode: UsersAllowlist, Allow: []string{"+33"}, UnknownText: "no"}}
	if user, _ := identify(t, d, list, said("+33", "hi")); user == "" || strings.Contains(user, "+33") {
		t.Fatalf("listed sender: %q", user)
	}
	if user, reply := identify(t, d, list, said("+44", "hi")); user != "" || reply != "no" {
		t.Fatalf("unlisted sender: %q %q", user, reply)
	}
	list.Users.Allow = nil
	if user, _ := identify(t, d, list, said("+33", "hi")); user != "" {
		t.Fatal("answered after being taken off the list")
	}
	open := InstanceSpec{ID: "open", Users: Users{Mode: UsersOpen}}
	a, _ := identify(t, d, open, said("a", "hi"))
	b, _ := identify(t, d, open, said("b", "hi"))
	again, _ := identify(t, d, open, said("a", "hi"))
	if a == "" || a == b || a != again {
		t.Fatalf("guests: %q %q %q", a, b, again)
	}
}

// fakeAPI answers as /v1 does: a message id is run once, and a wait may end before the turn.
type fakeAPI struct {
	mu            sync.Mutex
	conversations int
	ran           map[string]int
	calls         []string
	gone          map[string]bool
	busy          int
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Header.Get("Authorization")+" "+r.Header.Get("Runtime-User")+" "+r.URL.Path)
	answer := func(status int, v any) { w.WriteHeader(status); _ = json.NewEncoder(w).Encode(v) }
	if f.busy > 0 {
		f.busy--
		answer(http.StatusServiceUnavailable, map[string]any{"error": map[string]any{"code": "restarting", "retryable": true}})
		return
	}
	if r.URL.Path == "/v1/conversations" {
		f.conversations++
		answer(http.StatusCreated, map[string]any{"id": string(rune('a' - 1 + f.conversations))})
		return
	}
	id := strings.Split(r.URL.Path, "/")[3]
	if f.gone[id] {
		answer(http.StatusNotFound, map[string]any{"error": map[string]any{"code": "conversation_not_found"}})
		return
	}
	var in struct {
		Content         string `json:"content"`
		ClientMessageID string `json:"client_message_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	f.ran[in.ClientMessageID]++
	if f.ran[in.ClientMessageID] == 1 {
		answer(http.StatusOK, map[string]any{"status": "running"})
		return
	}
	answer(http.StatusOK, map[string]any{"status": "completed", "replies": []map[string]any{{"content": "in " + id}, {"content": in.Content}}})
}

func TestOnlyAStrangerCountsAsTheOwnersUsage(t *testing.T) {
	t.Parallel()
	ctx, store := context.Background(), newStore(t)
	d := NewDirectory(store)
	spec := InstanceSpec{ID: "app.wa/ana", Owner: "user-ana", Users: Users{Mode: UsersOpen}}
	billed := func(sender string) string {
		t.Helper()
		link, err := store.Link(ctx, spec.ID, sender)
		if err != nil {
			t.Fatal(err)
		}
		v, err := d.Identify(ctx, spec, said(sender, "hello"), link)
		if err != nil {
			t.Fatal(err)
		}
		if v.Person.UserID == spec.Owner {
			t.Fatal("a stranger acts as the owner of the account")
		}
		return v.Person.BilledTo
	}
	for range 2 {
		if got := billed("331"); got != "user-ana" {
			t.Fatalf("a stranger counts as %q", got)
		}
	}
	if err := store.SaveLink(ctx, cq.Link{Instance: spec.ID, Sender: "332", UserID: "user-ben"}); err != nil {
		t.Fatal(err)
	}
	if got := billed("332"); got != "" {
		t.Fatalf("a user of the app counts as %q", got)
	}
}

func TestAPersonKeepsOneConversationUntilItIsDeleted(t *testing.T) {
	t.Parallel()
	api := &fakeAPI{ran: map[string]int{}, gone: map[string]bool{}, busy: 1}
	server := httptest.NewServer(api)
	defer server.Close()
	store := newStore(t)
	h := &Host{people: NewDirectory(store), runtime: NewAPI(server.URL+"/", func(instance string) string { return "sk_" + instance })}
	spec, ctx := InstanceSpec{ID: "one", App: "helper", Users: Users{Mode: UsersOpen}}, context.Background()
	say := func(id, text string) (string, error) {
		link, err := store.Link(ctx, spec.ID, "+33")
		if err != nil {
			t.Fatal(err)
		}
		v, err := h.people.Identify(ctx, spec, said("+33", text), link)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := h.turn(ctx, spec, said("+33", text), Turn{Instance: spec.ID, App: spec.App, Person: *v.Person, MessageID: id, Text: text})
		return answer.Text, err
	}
	if _, err := say("m1", "one"); !channel.IsRetryable(err) {
		t.Fatalf("a restarting runtime is not retried: %v", err)
	}
	for _, c := range []struct{ id, text, want string }{{"m1", "one", "in a\n\none"}, {"m2", "two", "in a\n\ntwo"}} {
		if got, err := say(c.id, c.text); got != c.want || err != nil {
			t.Fatalf("%q, %v", got, err)
		}
	}
	api.gone["a"] = true
	if got, err := say("m3", "three"); got != "in b\n\nthree" || err != nil {
		t.Fatalf("after the deletion: %q, %v", got, err)
	}
	user := guestID("one", "+33")
	for _, call := range api.calls {
		if !strings.HasPrefix(call, "Bearer sk_one "+user+" ") {
			t.Errorf("a call without the key or the user: %q", call)
		}
	}
}

func TestARefusalOfTheRuntimeIsFinal(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"user_disabled","message":"this user is disabled"}}`))
	}))
	defer server.Close()
	_, err := NewAPI(server.URL, func(string) string { return "sk" }).Run(context.Background(), Turn{Person: Person{UserID: "u", Conversation: "c"}})
	if err == nil || channel.IsRetryable(err) || errors.Is(err, ErrNoConversation) || !strings.Contains(err.Error(), "user_disabled") {
		t.Fatal(err)
	}
}

func TestATurnCutByARestartGoesOn(t *testing.T) {
	t.Parallel()
	var asked []string
	cuts := 1
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Content string `json:"content"`
			ID      string `json:"client_message_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		asked = append(asked, in.ID)
		if len(asked) <= cuts {
			_, _ = w.Write([]byte(`{"status":"failed","files":[{"hash":"h1"}],"error":{"code":"daemon_restarted","message":"restarted"}}`))
			return
		}
		if !strings.HasSuffix(in.Content, "pay the bill") || in.Content == "pay the bill" {
			t.Errorf("the agent is not told that it already began: %q", in.Content)
		}
		_, _ = w.Write([]byte(`{"status":"completed","files":[{"hash":"h2"}],"replies":[{"content":"paid"}]}`))
	}))
	defer server.Close()
	run := func() (Answer, error) {
		asked = nil
		return NewAPI(server.URL, func(string) string { return "sk" }).Run(context.Background(), Turn{MessageID: "m", Text: "pay the bill", Person: Person{UserID: "u", Conversation: "c"}})
	}
	if got, err := run(); got.Text != "paid" || len(got.Files) != 2 || got.Files[0].Hash != "h1" || err != nil || strings.Join(asked, " ") != "m m.resume1" {
		t.Fatalf("%+v, %v, asked %v", got, err, asked)
	}
	cuts = 100
	if _, err := run(); err == nil || channel.IsRetryable(err) || len(asked) != maxResumes+1 {
		t.Fatalf("a runtime that restarts every time: %v, asked %v", err, asked)
	}
}
