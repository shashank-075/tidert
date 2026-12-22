package channelhost

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

type slowRuntime struct {
	noMedia
	turn time.Duration
}

func (s slowRuntime) Open(context.Context, string, string, Person) (string, error) { return "c", nil }

func (s slowRuntime) Run(ctx context.Context, _ Turn) (Answer, error) {
	select {
	case <-time.After(s.turn):
	case <-ctx.Done():
	}
	return Answer{Text: "ok"}, nil
}

// BenchmarkManyChatsAtOnce: n people write at the same moment, each turn lasts a second.
func BenchmarkManyChatsAtOnce(b *testing.B) {
	for _, n := range []int{100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			for range b.N {
				w := newWorldOn(b, slowRuntime{turn: time.Second})
				start := time.Now()
				var wg sync.WaitGroup
				for i := range n {
					wg.Add(1)
					go func() {
						defer wg.Done()
						w.post(b, "s", fmt.Sprint("e", i), fmt.Sprint("p", i), "hi")
					}()
				}
				wg.Wait()
				b.ReportMetric(float64(time.Since(start).Milliseconds()), "ms/all-stored")
				var at []time.Duration
				for range n {
					select {
					case <-w.sent:
						at = append(at, time.Since(start))
					case <-time.After(45 * time.Second):
						b.Fatalf("%d of %d answered", len(at), n)
					}
				}
				slices.Sort(at)
				b.ReportMetric(float64(at[n/2].Milliseconds()), "ms/p50")
				b.ReportMetric(float64(at[n*99/100].Milliseconds()), "ms/p99")
			}
		})
	}
}

// BenchmarkClaimInALongChat: the cost of taking a message of a chat with a long past.
func BenchmarkClaimInALongChat(b *testing.B) {
	for _, past := range []int{0, 20000} {
		b.Run(fmt.Sprint(past), func(b *testing.B) {
			s, ctx := newStore(b), context.Background()
			payload, _ := json.Marshal(channel.Event{ID: "x"})
			item := func(key string) cq.NewItem {
				return cq.NewItem{Direction: cq.Inbound, Instance: "one", Chat: "long", Key: key, Payload: payload}
			}
			if past > 0 {
				seedDone(b, s, past)
			}
			b.ResetTimer()
			for i := range b.N {
				if _, err := s.Add(ctx, item(fmt.Sprint("new", i))); err != nil {
					b.Fatal(err)
				}
				got, err := s.Claim(ctx, cq.Inbound, []string{"one"}, 1, time.Minute)
				if err != nil || len(got) != 1 {
					b.Fatal(len(got), err)
				}
				if err := s.Finish(ctx, got[0]); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
