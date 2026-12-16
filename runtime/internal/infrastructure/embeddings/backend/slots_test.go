package backend

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitQueue[T any](t *testing.T, s *slots[T], n int) {
	t.Helper()
	for range 2000 {
		s.mu.Lock()
		got := len(s.queries) + len(s.documents)
		s.mu.Unlock()
		if got == n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("the queue never reached %d", n)
}

func TestSlots_SearchesPassBeforeDocumentsWithoutStarvingThem(t *testing.T) {
	s := newSlots([]int{1})
	held, _ := s.acquire(context.Background(), true)
	order := make(chan string, 64)
	waiting := 0
	join := func(query bool, name string) {
		go func() {
			item, _ := s.acquire(context.Background(), query)
			order <- name
			s.release(item)
		}()
		waiting++
		waitQueue(t, s, waiting)
	}
	join(false, "d")
	join(false, "d")
	for range queriesPerDocument + 2 {
		join(true, "q")
	}
	s.release(held)
	var got strings.Builder
	for range waiting {
		got.WriteString(<-order)
	}
	if want := strings.Repeat("q", queriesPerDocument) + "d" + "qq" + "d"; got.String() != want {
		t.Fatalf("served %s, want %s", got.String(), want)
	}
}

func TestSlots_ACallerThatGivesUpLeavesTheQueue(t *testing.T) {
	s := newSlots([]int{1})
	held, _ := s.acquire(context.Background(), true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := s.acquire(ctx, true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	waitQueue(t, s, 0)
	s.release(held)
	if _, err := s.acquire(context.Background(), false); err != nil {
		t.Fatal("the slot was lost with the caller that gave up")
	}
}

// Callers that come, run and give up at random never lose a slot nor share one.
func TestSlots_KeepsEverySlotUnderContention(t *testing.T) {
	s := newSlots([]int{0, 1, 2})
	var busy [3]atomic.Bool
	var wg sync.WaitGroup
	for g := range 48 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration((g+i)%5)*50*time.Microsecond)
				if item, err := s.acquire(ctx, g%2 == 0); err == nil {
					if busy[item].Swap(true) {
						t.Error("two callers hold one slot")
					}
					busy[item].Store(false)
					s.release(item)
				}
				cancel()
			}
		}()
	}
	wg.Wait()
	if len(s.free) != 3 || len(s.queries)+len(s.documents) != 0 {
		t.Fatalf("%d slots free, %d callers queued, want 3 and 0", len(s.free), len(s.queries)+len(s.documents))
	}
}

func TestSlots_AHopelessWaitIsRefusedAtOnce(t *testing.T) {
	clock := time.Now()
	s := newSlots([]int{1})
	s.now = func() time.Time { return clock }
	held, _ := s.acquire(context.Background(), true)
	for i := range 3 {
		go func() { _, _ = s.acquire(context.Background(), true) }()
		waitQueue(t, s, i+1)
	}
	s.every = 500 * time.Millisecond // three wait: a fourth would start after two seconds
	soon, cancel := context.WithDeadline(context.Background(), clock.Add(time.Second))
	defer cancel()
	if _, err := s.acquire(soon, true); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy without waiting for the deadline", err)
	}
	waitQueue(t, s, 3)
	later, cancelLater := context.WithDeadline(context.Background(), clock.Add(time.Minute))
	defer cancelLater()
	go func() { _, _ = s.acquire(later, true) }()
	waitQueue(t, s, 4)

	// The pace is learned from runs ending while callers wait.
	before := s.every
	s.release(held)
	clock = clock.Add(10 * time.Millisecond)
	s.release(held)
	if s.every >= before {
		t.Fatalf("pace %s after a fast run, was %s", s.every, before)
	}
}
