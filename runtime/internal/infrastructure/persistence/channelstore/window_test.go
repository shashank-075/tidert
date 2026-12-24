package channelstore

import (
	"context"
	"testing"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
)

func out(sender, key string) cq.NewItem {
	return cq.NewItem{Direction: cq.Outbound, Instance: "one", Chat: sender, Sender: sender, Key: key, Payload: []byte(key)}
}

func TestAHeldMessageWaitsForItsPersonAndNothingElse(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	for _, who := range []string{"sam", "ana"} {
		if err := q.SaveLink(ctx, cq.Link{Instance: "one", Sender: who, UserID: who}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := q.Add(ctx, out("sam", "first"), out("sam", "second")); err != nil {
		t.Fatal(err)
	}
	day := time.Now().Add(-24 * time.Hour)
	first := claim(t, q, cq.Outbound, time.Minute)[0]
	first.MessageID = "template-1"
	if held, err := q.Hold(ctx, first, day); !held || err != nil {
		t.Fatalf("hold: %v, %v", held, err)
	}
	behind := claim(t, q, cq.Outbound, time.Minute)
	if len(behind) != 1 || string(behind[0].Payload) != "second" || !behind[0].Link.Heard.IsZero() {
		t.Fatalf("what follows a held message must go: %+v", behind)
	}
	if err := q.Heard(ctx, "one", "ana", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := claim(t, q, cq.Outbound, time.Minute); len(got) != 0 {
		t.Fatalf("another person wrote: %+v", got)
	}
	if o, err := q.Outcomes(ctx, "one", []string{"first"}); err != nil || !o[0].Held || o[0].Done {
		t.Fatalf("outcome: %+v, %v", o, err)
	}
	if err := q.Heard(ctx, "one", "sam", time.Now()); err != nil {
		t.Fatal(err)
	}
	// Whoever claimed the second one before the person wrote must not hold it now: nobody would free it.
	if held, err := q.Hold(ctx, behind[0], day); held || err != nil {
		t.Fatalf("held for a person who has just written: %v, %v", held, err)
	}
	if err := q.Finish(ctx, behind[0]); err != nil {
		t.Fatal(err)
	}
	got := claim(t, q, cq.Outbound, time.Minute)
	if len(got) != 1 || string(got[0].Payload) != "first" || got[0].Attempts != 1 || got[0].Link.Heard.IsZero() {
		t.Fatalf("once the person wrote: %+v", got)
	}
}

func TestAMessageThePlatformLostIsFailed(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	if _, err := q.Add(ctx, out("sam", "a"), out("ana", "b")); err != nil {
		t.Fatal(err)
	}
	for _, it := range claim(t, q, cq.Outbound, time.Minute) {
		if string(it.Payload) == "a" {
			it.MessageID = "wamid.a"
		}
		if err := q.Finish(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	for _, none := range []string{"", "wamid.other"} {
		if it, err := q.Undelivered(ctx, "one", none, "no"); it != nil || err != nil {
			t.Fatalf("%q: %+v, %v", none, it, err)
		}
	}
	// Twice: the worker may stop before it records that it handled the platform's word.
	for range 2 {
		if it, err := q.Undelivered(ctx, "one", "wamid.a", "blocked"); err != nil || it == nil || string(it.Payload) != "a" {
			t.Fatalf("%+v, %v", it, err)
		}
	}
	got, err := q.Outcomes(ctx, "one", []string{"a", "b"})
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	for _, o := range got {
		if o.Failed != (o.Key == "a") || (o.Failed && o.Reason != "blocked") {
			t.Errorf("%+v", o)
		}
	}
}

func TestAMessageOutlivesItsInvitation(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	if _, err := q.Add(ctx, out("sam", "news")); err != nil {
		t.Fatal(err)
	}
	day := time.Now().Add(-24 * time.Hour)
	invited := func(sender string, since time.Time, want bool) {
		t.Helper()
		if got, err := q.Invited(ctx, "one", sender, since); got != want || err != nil {
			t.Fatalf("%s invited: %v, %v; want %v", sender, got, err, want)
		}
	}
	it := claim(t, q, cq.Outbound, time.Minute)[0]
	it.MessageID = "template-1"
	invited("sam", day, false)
	if held, err := q.Hold(ctx, it, day); !held || err != nil {
		t.Fatal(held, err)
	}
	invited("sam", day, true)
	invited("ana", day, false)
	invited("sam", time.Now().Add(time.Minute), false)

	if lost, err := q.Undelivered(ctx, "one", "template-1", "refused"); err != nil || lost == nil || !lost.Held {
		t.Fatalf("a lost invitation: %+v, %v", lost, err)
	}
	invited("sam", day, false)
	if o, err := q.Outcomes(ctx, "one", []string{"news"}); err != nil || !o[0].Held || o[0].Failed || o[0].Reason != "refused" {
		t.Fatalf("outcome: %+v, %v", o, err)
	}
	if err := q.SaveLink(ctx, cq.Link{Instance: "one", Sender: "sam", UserID: "sam"}); err != nil {
		t.Fatal(err)
	}
	if err := q.Heard(ctx, "one", "sam", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := claim(t, q, cq.Outbound, time.Minute); len(got) != 1 || string(got[0].Payload) != "news" {
		t.Fatalf("once the person wrote: %+v", got)
	}
}

func TestPurgeForgetsWhatWasHeldTooLong(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	if _, err := q.Add(ctx, out("sam", "old")); err != nil {
		t.Fatal(err)
	}
	if held, err := q.Hold(ctx, claim(t, q, cq.Outbound, time.Minute)[0], time.Now()); !held || err != nil {
		t.Fatal(held, err)
	}
	if n, err := q.Purge(ctx, time.Now().Add(-time.Hour), 10); n != 0 || err != nil {
		t.Fatalf("too early: %d, %v", n, err)
	}
	if n, err := q.Purge(ctx, time.Now().Add(time.Hour), 10); n != 1 || err != nil {
		t.Fatalf("purged %d, %v", n, err)
	}
}
