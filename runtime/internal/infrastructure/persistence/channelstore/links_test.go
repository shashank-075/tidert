package channelstore

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
)

func TestACodeLinksOneSenderOnce(t *testing.T) {
	t.Parallel()
	s, ctx := newStore(t), context.Background()
	if err := s.SaveCode(ctx, "one", "h", "ana", nil, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if l, err := s.Redeem(ctx, "other", "h", "x"); l != nil || err != nil {
		t.Fatalf("a code worked on another instance: %v %v", l, err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for i := range 8 {
		wg.Go(func() {
			l, err := s.Redeem(ctx, "one", "h", fmt.Sprint("sender", i))
			if err != nil {
				t.Error(err)
			}
			if l != nil {
				mu.Lock()
				won++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	links, err := s.ListLinks(ctx, "one", "", "", 10)
	if won != 1 || len(links) != 1 || links[0].UserID != "ana" || err != nil {
		t.Fatalf("%d senders used the code; links %v, %v", won, links, err)
	}
}

func TestAnExpiredCodeLinksNobody(t *testing.T) {
	t.Parallel()
	s, ctx := newStore(t), context.Background()
	if err := s.SaveCode(ctx, "one", "h", "ana", nil, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if l, err := s.Redeem(ctx, "one", "h", "x"); l != nil || err != nil {
		t.Fatalf("%v %v", l, err)
	}
}

func TestAConversationIsNotGivenToTheNextUserOfASender(t *testing.T) {
	t.Parallel()
	s, ctx := newStore(t), context.Background()
	before := cq.Link{Instance: "one", Sender: "x", UserID: "ana"}
	if err := s.SaveLink(ctx, before); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveLink(ctx, cq.Link{Instance: "one", Sender: "x", UserID: "ben"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetConversation(ctx, before, "conversation-of-ana"); err != nil {
		t.Fatal(err)
	}
	if l, err := s.Link(ctx, "one", "x"); err != nil || l.UserID != "ben" || l.Conversation != "" {
		t.Fatalf("%+v %v", l, err)
	}
	if err := s.DeleteLink(ctx, "one", "x"); err != nil {
		t.Fatal(err)
	}
	if l, err := s.Link(ctx, "one", "x"); l != nil || err != nil {
		t.Fatalf("still linked: %v %v", l, err)
	}
}

func TestAnAssignedLinkKeepsWhatIsTheUsers(t *testing.T) {
	t.Parallel()
	s, ctx := newStore(t), context.Background()
	assign := func(user, about string) cq.Link {
		t.Helper()
		var raw []byte
		if about != "" {
			raw = []byte(about)
		}
		if err := s.Assign(ctx, "one", "p", user, raw); err != nil {
			t.Fatal(err)
		}
		l, err := s.Link(ctx, "one", "p")
		if err != nil || l == nil {
			t.Fatal(l, err)
		}
		return *l
	}
	first := assign("ana", `{"city":"Lyon"}`)
	if err := s.SetConversation(ctx, first, "c1"); err != nil {
		t.Fatal(err)
	}
	if l := assign("ana", ""); l.Conversation != "c1" || string(l.Context) != `{"city":"Lyon"}` {
		t.Fatalf("the same user without a context: %+v", l)
	}
	if l := assign("ana", `{"city":"Paris"}`); l.Conversation != "c1" || string(l.Context) != `{"city":"Paris"}` {
		t.Fatalf("the same user in another city: %+v", l)
	}
	if l := assign("bob", ""); l.UserID != "bob" || l.Conversation != "" || l.Context != nil {
		t.Fatalf("another user inherited: %+v", l)
	}
}
