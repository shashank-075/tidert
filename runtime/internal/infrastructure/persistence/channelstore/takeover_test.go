package channelstore

import (
	"context"
	"testing"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
)

func TestTakingAChatOver(t *testing.T) {
	t.Parallel()
	q, ctx := newStore(t), context.Background()
	if _, err := q.Add(ctx, in("sam", "first"), in("ana", "hers"), in("sam", "second")); err != nil {
		t.Fatal(err)
	}
	var first cq.Item
	for _, it := range claim(t, q, cq.Inbound, time.Minute) {
		if string(it.Payload) == "first" {
			first = it
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	over := cq.Takeover{Instance: "one", Sender: "sam", Chat: "sam", Until: now.Add(time.Hour), Limit: 1000, Told: func(dropped []cq.Item) []cq.ToldEntry {
		var out []cq.ToldEntry
		for _, it := range dropped {
			out = append(out, cq.ToldEntry{By: cq.ToldByPerson, ID: it.Key, Text: string(it.Payload)})
		}
		return append(out, cq.ToldEntry{By: cq.ToldByHuman, ID: "h", Text: "hello"})
	}}
	if link, dropped, err := q.TakeOver(ctx, over); link != nil || len(dropped) != 0 || err != nil {
		t.Fatalf("someone unknown: %+v %v %v", link, dropped, err)
	}
	over.Guest = "guest"
	link, dropped, err := q.TakeOver(ctx, over)
	if err != nil || link.UserID != "guest" || !link.PausedUntil.Equal(over.Until) || len(dropped) != 2 || string(dropped[0].Payload) != "first" {
		t.Fatalf("took over: %+v %+v %v", link, dropped, err)
	}
	if err := q.Finish(ctx, first); err == nil {
		t.Fatal("the worker of a message that was given up could still answer it")
	}
	told := string(link.Told)
	// The same message handled again after a crash changes nothing, and a shorter pause does not cut a longer one.
	over.Until = now.Add(time.Minute)
	over.Told = func([]cq.Item) []cq.ToldEntry { return []cq.ToldEntry{{By: cq.ToldByHuman, ID: "h", Text: "hello"}} }
	if link, _, err = q.TakeOver(ctx, over); err != nil || string(link.Told) != told || !link.PausedUntil.Equal(now.Add(time.Hour)) {
		t.Fatalf("again: %s until %s, %v", link.Told, link.PausedUntil, err)
	}
	if err := q.Note(ctx, "one", "sam", 60, cq.ToldEntry{By: cq.ToldByPerson, ID: "n", Text: "last"}); err != nil {
		t.Fatal(err)
	}
	if link, err = q.Link(ctx, "one", "sam"); err != nil || string(link.Told) != `[{"by":"person","id":"n","text":"last"}]` {
		t.Fatalf("beyond the limit: %s, %v", link.Told, err)
	}
	if _, err := q.Add(ctx, in("sam", "third")); err != nil {
		t.Fatal(err)
	}
	got := claim(t, q, cq.Inbound, time.Minute)
	if len(got) != 1 {
		t.Fatalf("claimed %+v", got)
	}
	if link, err := q.Resume(ctx, "one", "sam"); err != nil || !link.PausedUntil.IsZero() {
		t.Fatalf("resumed: %+v, %v", link, err)
	}
	if link, err := q.Resume(ctx, "one", "nobody"); link != nil || err != nil {
		t.Fatalf("resumed nobody: %+v, %v", link, err)
	}
}
