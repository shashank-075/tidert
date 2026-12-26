package routes

import (
	"sync/atomic"
	"time"
)

const defaultCallMaxDuration = 10 * time.Minute

var callMaxDuration atomic.Int64

func init() { callMaxDuration.Store(int64(defaultCallMaxDuration)) }

func SetCallMaxDuration(d time.Duration) {
	if d > 0 {
		callMaxDuration.Store(int64(d))
	}
}

func callDeadline() time.Time { return time.Now().Add(time.Duration(callMaxDuration.Load())) }
