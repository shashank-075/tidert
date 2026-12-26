package channelstore

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/channelstore/channeltestdb"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	db := channeltestdb.Open(t)
	s, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func in(chat, key string) cq.NewItem {
	return cq.NewItem{Direction: cq.Inbound, Instance: "one", Chat: chat, Key: key, Payload: []byte(key)}
}

func claim(t *testing.T, q *Store, d cq.Direction, lease time.Duration) []cq.Item {
	t.Helper()
	items, err := q.Claim(context.Background(), d, []string{"one"}, 10, lease)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func TestAMessageDeliveredTwiceIsStoredOnce(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	if n, err := q.Add(ctx, in("a", "1"), in("a", "2")); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := q.Add(ctx, in("a", "2"), in("a", "3")); n != 1 || err != nil {
		t.Fatal(n, err)
	}
}

func TestAnItemAbsorbsTheOnesBehindItOrNone(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	if _, err := q.Add(ctx, in("a", "a1"), in("b", "b1"), in("a", "a2"), in("a", "a3")); err != nil {
		t.Fatal(err)
	}
	first := claim(t, q, cq.Inbound, time.Minute)[0]
	behind, err := q.Following(ctx, first)
	if err != nil || len(behind) != 2 || string(behind[0].Payload) != "a2" || behind[0].At.IsZero() {
		t.Fatalf("behind a1: %v, %v", behind, err)
	}
	stale := first
	stale.ClaimToken = "someone else"
	if err := q.Absorb(ctx, stale, behind[:1], []byte("x")); !errors.Is(err, cq.ErrLeaseLost) {
		t.Fatalf("a worker that lost the item absorbed others: %v", err)
	}
	if err := q.Absorb(ctx, first, behind[:1], []byte("a1+a2")); err != nil {
		t.Fatal(err)
	}
	if err := q.Absorb(ctx, first, behind[:1], []byte("again")); !errors.Is(err, cq.ErrLeaseLost) {
		t.Fatalf("a2 was absorbed twice: %v", err)
	}
	if err := q.Retry(ctx, first, 0, "crash"); err != nil {
		t.Fatal(err)
	}
	if again := claim(t, q, cq.Inbound, time.Minute); len(again) != 1 || string(again[0].Payload) != "a1+a2" {
		t.Fatalf("after a crash: %v", again)
	}
	if err := q.Finish(ctx, heldNow(t, q, first.ID)); err != nil {
		t.Fatal(err)
	}
	if next := claim(t, q, cq.Inbound, time.Minute); len(next) != 1 || string(next[0].Payload) != "a3" {
		t.Fatalf("a3 comes next, got %v", next)
	}
}

// heldNow reads an item back as the worker that holds it sees it.
func heldNow(t *testing.T, q *Store, id uint64) cq.Item {
	t.Helper()
	var r row
	if err := q.db.First(&r, id).Error; err != nil {
		t.Fatal(err)
	}
	return r.item()
}

func TestOneChatIsHandledInOrderAndChatsInParallel(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	if _, err := q.Add(ctx, in("a", "a1"), in("a", "a2"), in("b", "b1")); err != nil {
		t.Fatal(err)
	}
	first := claim(t, q, cq.Inbound, time.Minute)
	if len(first) != 2 || string(first[0].Payload) != "a1" || string(first[1].Payload) != "b1" {
		t.Fatalf("claimed %v", first)
	}
	if more := claim(t, q, cq.Inbound, time.Minute); len(more) != 0 {
		t.Fatalf("a2 was claimed while a1 runs: %v", more)
	}
	if err := q.Retry(ctx, first[0], time.Hour, "the model is down"); err != nil {
		t.Fatal(err)
	}
	if more := claim(t, q, cq.Inbound, time.Minute); len(more) != 0 {
		t.Fatalf("a2 went before a1, which is waiting: %v", more)
	}
}

func TestAWorkerThatDiedIsReplacedAndCannotAnswerAnymore(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	if _, err := q.Add(ctx, in("a", "a1")); err != nil {
		t.Fatal(err)
	}
	dead := claim(t, q, cq.Inbound, time.Millisecond)[0]
	time.Sleep(5 * time.Millisecond)
	alive := claim(t, q, cq.Inbound, time.Minute)
	if len(alive) != 1 || alive[0].Attempts != 2 {
		t.Fatalf("not taken over: %v", alive)
	}
	answer := cq.NewItem{Direction: cq.Outbound, Instance: "one", Chat: "a", Key: "a1:0", Payload: []byte("hi")}
	if err := q.Finish(ctx, dead, answer); !errors.Is(err, cq.ErrLeaseLost) {
		t.Fatalf("the replaced worker finished: %v", err)
	}
	if out := claim(t, q, cq.Outbound, time.Minute); len(out) != 0 {
		t.Fatalf("the replaced worker's answer was stored: %v", out)
	}
	if err := q.Finish(ctx, alive[0], answer); err != nil {
		t.Fatal(err)
	}
	if out := claim(t, q, cq.Outbound, time.Minute); len(out) != 1 {
		t.Fatalf("answers: %v", out)
	}
}

func TestAFailedMessageFreesItsChat(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	if _, err := q.Add(ctx, in("a", "a1"), in("a", "a2")); err != nil {
		t.Fatal(err)
	}
	if err := q.Fail(ctx, claim(t, q, cq.Inbound, time.Minute)[0], "no"); err != nil {
		t.Fatal(err)
	}
	if next := claim(t, q, cq.Inbound, time.Minute); len(next) != 1 || string(next[0].Payload) != "a2" {
		t.Fatalf("next: %v", next)
	}
}

func TestManyWorkersHandleEveryMessageOnceAndInOrder(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	const chats, each = 5, 8
	for i := range each {
		for c := range chats {
			if _, err := q.Add(ctx, in(fmt.Sprint(c), fmt.Sprintf("%d-%d", c, i))); err != nil {
				t.Fatal(err)
			}
		}
	}
	var mu sync.Mutex
	seen, total := map[string][]string{}, 0
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				items, err := q.Claim(ctx, cq.Inbound, []string{"one"}, 3, time.Minute)
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				for _, it := range items {
					seen[it.Chat] = append(seen[it.Chat], string(it.Payload))
					total++
				}
				finished := total >= chats*each
				mu.Unlock()
				for _, it := range items {
					if err := q.Finish(ctx, it); err != nil {
						t.Error(err)
					}
				}
				if finished {
					return
				}
			}
		}()
	}
	wg.Wait()
	if total != chats*each {
		t.Fatalf("handled %d, want %d", total, chats*each)
	}
	for chat, got := range seen {
		for i, payload := range got {
			if payload != fmt.Sprintf("%s-%d", chat, i) {
				t.Errorf("%s out of order: %v", chat, got)
				break
			}
		}
	}
}

func TestLeasesAreKeptTogetherAndTheLostOnesNamed(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	if _, err := q.Add(ctx, in("a", "a1"), in("b", "b1")); err != nil {
		t.Fatal(err)
	}
	stale := claim(t, q, cq.Inbound, time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	fresh := claim(t, q, cq.Inbound, 50*time.Millisecond)
	lost, err := q.Extend(ctx, append(stale[:1:1], fresh...), time.Minute)
	if err != nil || len(lost) != 1 || lost[0].ClaimToken != stale[0].ClaimToken {
		t.Fatalf("lost %v, %v", lost, err)
	}
	time.Sleep(60 * time.Millisecond)
	if again := claim(t, q, cq.Inbound, time.Minute); len(again) != 0 {
		t.Fatalf("a kept lease was taken: %v", again)
	}
}

func TestPurgeDeletesWhatEndedOnly(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	if _, err := q.Add(ctx, in("a", "a1"), in("b", "b1"), in("c", "c1")); err != nil {
		t.Fatal(err)
	}
	items := claim(t, q, cq.Inbound, time.Minute)
	if err := errors.Join(q.Finish(ctx, items[0]), q.Fail(ctx, items[1], "no")); err != nil {
		t.Fatal(err)
	}
	if n, err := q.Purge(ctx, time.Now().UTC().Add(-time.Hour), 10); n != 0 || err != nil {
		t.Fatalf("recent items deleted: %d %v", n, err)
	}
	if n, err := q.Purge(ctx, time.Now().UTC().Add(time.Minute), 10); n != 2 || err != nil {
		t.Fatalf("deleted %d, want 2: %v", n, err)
	}
	if err := q.Finish(ctx, items[2]); err != nil {
		t.Fatalf("an unfinished item was deleted: %v", err)
	}
}

func TestAnInstanceThatIsNotOpenHereIsLeftToTheOthers(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	if _, err := q.Add(ctx, in("a", "a1")); err != nil {
		t.Fatal(err)
	}
	if items, err := q.Claim(ctx, cq.Inbound, []string{"two"}, 10, time.Minute); len(items) != 0 || err != nil {
		t.Fatal(items, err)
	}
	if items := claim(t, q, cq.Inbound, time.Minute); len(items) != 1 || items[0].Attempts != 1 {
		t.Fatalf("%+v", items)
	}
}

func TestAProviderIsClaimedWithAllItsAccounts(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	at := func(instance string) cq.NewItem {
		return cq.NewItem{Direction: cq.Inbound, Instance: instance, Chat: "c", Key: "k", Payload: []byte("{}")}
	}
	if n, err := q.Add(ctx, at("app.inbox/ana"), at("app.inbox/ben"), at("app.inboxes/eve"), at("app.other")); n != 4 || err != nil {
		t.Fatal(n, err)
	}
	items, err := q.Claim(ctx, cq.Inbound, []string{"app.inbox"}, 10, time.Minute)
	if err != nil || len(items) != 2 || items[0].Instance != "app.inbox/ana" || items[1].Instance != "app.inbox/ben" {
		t.Fatalf("%+v, %v", items, err)
	}
}

func TestAMessageStoredBeforeTheUpdateIsStillClaimed(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	if _, err := q.Add(ctx, in("a", "a1")); err != nil {
		t.Fatal(err)
	}
	if err := q.db.Exec("UPDATE channel_items SET provider = ''").Error; err != nil {
		t.Fatal(err)
	}
	if items := claim(t, q, cq.Inbound, time.Minute); len(items) != 1 {
		t.Fatalf("%+v", items)
	}
}

func TestAnItemGivenBackKeepsItsAttempts(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	if _, err := q.Add(ctx, in("a", "a1")); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		items := claim(t, q, cq.Inbound, time.Minute)
		if len(items) != 1 || items[0].Attempts != 1 {
			t.Fatalf("%+v", items)
		}
		if err := q.Release(ctx, items[0], 0); err != nil {
			t.Fatal(err)
		}
	}
	item := claim(t, q, cq.Inbound, time.Minute)[0]
	if err := q.Release(ctx, item, time.Hour); err != nil {
		t.Fatal(err)
	}
	if items := claim(t, q, cq.Inbound, time.Minute); len(items) != 0 {
		t.Fatalf("claimed before its time: %+v", items)
	}
	if err := q.Release(ctx, item, 0); !errors.Is(err, cq.ErrLeaseLost) {
		t.Fatal(err)
	}
}
