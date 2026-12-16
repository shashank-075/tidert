package backend

import (
	"context"
	"errors"
	"sync"
	"time"
)

// queriesPerDocument is how many waiting searches pass before a waiting document does: people wait for a search and
// nobody waits for an index, but an index must still get built on an instance that searches without a pause.
const queriesPerDocument = 16

// slots hands out the runs of a model, searches first. A caller that gives up leaves the queue, so a search nobody
// waits for any more never costs a run: under overload, that work would delay the searches still wanted.
type slots[T any] struct {
	mu        sync.Mutex
	free      []T
	queries   []chan T
	documents []chan T
	passed    int // searches served since the last document, while one waited

	// every is the average time between two runs ending while callers wait: the queue's length times it is the wait.
	every    time.Duration
	released time.Time
	now      func() time.Time
}

// ErrBusy answers a caller whose turn would come after its deadline: it learns now, not at the deadline, and does
// without the model. Tool search then ranks by keywords at once.
var ErrBusy = errors.New("the model is busy: this request would wait past its deadline")

func newSlots[T any](items []T) *slots[T] { return &slots[T]{free: items, now: time.Now} }

func (s *slots[T]) acquire(ctx context.Context, query bool) (T, error) {
	var none T
	if err := ctx.Err(); err != nil {
		return none, err
	}
	s.mu.Lock()
	if n := len(s.free); n > 0 {
		item := s.free[n-1]
		s.free = s.free[:n-1]
		s.mu.Unlock()
		return item, nil
	}
	if deadline, ok := ctx.Deadline(); ok && query && s.now().Add(time.Duration(len(s.queries)+1)*s.every).After(deadline) {
		s.mu.Unlock()
		return none, ErrBusy
	}
	turn := make(chan T, 1)
	if query {
		s.queries = append(s.queries, turn)
	} else {
		s.documents = append(s.documents, turn)
	}
	s.mu.Unlock()
	select {
	case item := <-turn:
		return item, nil
	case <-ctx.Done():
	}
	s.mu.Lock()
	left := remove(&s.queries, turn) || remove(&s.documents, turn)
	s.mu.Unlock()
	if !left {
		s.release(<-turn) // handed over while giving up: the next caller takes it
	}
	return none, ctx.Err()
}

func (s *slots[T]) release(item T) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if waiting := len(s.queries) + len(s.documents); waiting == 0 {
		s.released = time.Time{} // idle time says nothing about how fast runs end
	} else {
		if !s.released.IsZero() {
			s.every += (now.Sub(s.released) - s.every) / 16
		}
		s.released = now
	}
	next := &s.queries
	if len(s.queries) == 0 || (len(s.documents) > 0 && s.passed >= queriesPerDocument) {
		next = &s.documents
	}
	if len(*next) == 0 {
		s.free = append(s.free, item)
		return
	}
	if next == &s.documents {
		s.passed = 0
	} else if len(s.documents) > 0 {
		s.passed++
	}
	turn := (*next)[0]
	(*next)[0] = nil
	*next = (*next)[1:]
	turn <- item
}

func remove[T any](queue *[]chan T, turn chan T) bool {
	for i, c := range *queue {
		if c == turn {
			*queue = append((*queue)[:i], (*queue)[i+1:]...)
			return true
		}
	}
	return false
}

type queryKey struct{}

// ForQuery marks a request someone waits for: it passes before documents.
func ForQuery(ctx context.Context) context.Context { return context.WithValue(ctx, queryKey{}, true) }

func isQuery(ctx context.Context) bool { v, _ := ctx.Value(queryKey{}).(bool); return v }
