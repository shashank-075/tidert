package channelstore_test

import (
	"errors"
	"testing"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/channelstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/channelstore/channeltestdb"
)

func TestAnAccountIsOnePersonsAndLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	s, err := channelstore.New(channeltestdb.Open(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	ana := cq.Account{Instance: "app.wa/ana", Owner: "u1", Key: "1", Sealed: "x", Revision: "r1"}
	ben := cq.Account{Instance: "app.wa/ben", Owner: "u2", Key: "2", Sealed: "y", Revision: "r2"}
	for _, a := range []cq.Account{ana, ben} {
		if err := s.SaveAccount(ctx, a); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveLink(ctx, cq.Link{Instance: a.Instance, Sender: "336", UserID: "guest"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Add(ctx, cq.NewItem{Direction: cq.Outbound, Instance: a.Instance, Chat: "336", Key: "k", Payload: []byte("{}")}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SaveAccount(ctx, cq.Account{Instance: "app.wa/eve", Owner: "u3", Key: "1", Revision: "r"}); !errors.Is(err, cq.ErrAccountTaken) {
		t.Fatalf("a second account with the same key: %v", err)
	}
	if err := s.SaveAccount(ctx, cq.Account{Instance: "other.wa/eve", Owner: "u3", Key: "1", Revision: "r"}); err != nil {
		t.Fatalf("the same key in another app: %v", err)
	}
	if list, err := s.Accounts(ctx, "app.wa", "u2", "", 10); err != nil || len(list) != 1 || list[0].Instance != ben.Instance {
		t.Fatalf("the accounts of one user: %+v, %v", list, err)
	}

	for _, at := range []string{"app.wa/gone", "app.wax/kept"} {
		if err := s.SaveLink(ctx, cq.Link{Instance: at, Sender: "337", UserID: "deleted"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ForgetUser(ctx, []string{"app.wa"}, "deleted"); err != nil {
		t.Fatal(err)
	}
	gone, _ := s.Link(ctx, "app.wa/gone", "337")
	kept, _ := s.Link(ctx, "app.wax/kept", "337")
	if gone != nil || kept == nil {
		t.Fatalf("a deleted user: %+v on an account, %+v on another provider", gone, kept)
	}

	before := time.Now().Add(-time.Second)
	if ok, err := s.RemoveAccount(ctx, ana.Instance); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := s.RemoveAccount(ctx, ana.Instance); ok || err != nil {
		t.Fatalf("removed twice: %v, %v", ok, err)
	}
	if a, err := s.Account(ctx, ana.Instance); a != nil || err != nil {
		t.Fatalf("still there: %+v, %v", a, err)
	}
	if l, err := s.Link(ctx, ana.Instance, "336"); l != nil || err != nil {
		t.Fatalf("its link is still there: %+v, %v", l, err)
	}
	if l, _ := s.Link(ctx, ben.Instance, "336"); l == nil {
		t.Fatal("the link of another account was deleted")
	}
	got, err := s.Claim(ctx, cq.Outbound, []string{"app.wa"}, 10, time.Minute)
	if err != nil || len(got) != 1 || got[0].Instance != ben.Instance {
		t.Fatalf("what is left to send: %+v, %v", got, err)
	}
	changed, err := s.AccountsAfter(ctx, "app.wa", before, "", 10)
	if err != nil || len(changed) != 2 || !changed[0].Removed || changed[0].Sealed != "" || changed[1].Removed {
		t.Fatalf("what other workers see: %+v, %v", changed, err)
	}
	left := func(keep time.Duration) int {
		t.Helper()
		if _, err := s.Purge(ctx, time.Now().Add(-keep), 10); err != nil {
			t.Fatal(err)
		}
		all, err := s.AccountsAfter(ctx, "app.wa", before, "", 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(all)
	}
	if n := left(time.Hour); n != 2 {
		t.Fatalf("a removal is forgotten before the other workers saw it: %d left", n)
	}
	if n := left(-time.Minute); n != 1 {
		t.Fatalf("%d accounts left, want the connected one only", n)
	}
	ana.Key = "3"
	if err := s.SaveAccount(ctx, ana); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.Account(ctx, ana.Instance); a == nil || a.Key != "3" {
		t.Fatalf("connected again: %+v", a)
	}
}
