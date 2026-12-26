package channelstore_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/channelstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/channelstore/channeltestdb"
)

// BenchmarkClaimAmongManyAccounts: what taking one message costs when a provider has many accounts, and what looking for
// one costs when there is none.
func BenchmarkClaimAmongManyAccounts(b *testing.B) {
	for _, n := range []int{1, 1000, 10000} {
		store, err := channelstore.New(channeltestdb.Open(b))
		if err != nil {
			b.Fatal(err)
		}
		ctx, sent := context.Background(), 0
		accounts := make([]string, n)
		for i := range accounts {
			accounts[i] = fmt.Sprintf("support.inbox/account-%06d", i)
		}
		b.Run(fmt.Sprint("message/", n), func(b *testing.B) {
			for i := range b.N {
				at := accounts[i%n]
				sent++
				if _, err := store.Add(ctx, cq.NewItem{Direction: cq.Inbound, Instance: at, Chat: "c", Key: fmt.Sprint(sent), Payload: []byte("{}")}); err != nil {
					b.Fatal(err)
				}
				got, err := store.Claim(ctx, cq.Inbound, []string{"support.inbox"}, 1, time.Minute)
				if err != nil || len(got) != 1 {
					b.Fatal(len(got), err)
				}
				if err := store.Finish(ctx, got[0]); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprint("nothing/", n), func(b *testing.B) {
			for range b.N {
				if _, err := store.Claim(ctx, cq.Inbound, []string{"support.inbox"}, 1, time.Minute); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
