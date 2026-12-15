package server

import (
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// restartRetrySeconds is how long a refused caller is told to wait before it sends its message again.
const restartRetrySeconds = 2

const restartingMessage = "the runtime is restarting; send the message again in a moment"

// messageGate is closed when the daemon starts to stop. A message a person sends is then refused before it is recorded,
// so the sender sends it again to the next process, instead of being accepted into a turn the stop would cut. Messages
// that nobody would send again (a channel's webhook, a background wake) do not pass here and are still taken.
type messageGate struct {
	mu     sync.Mutex
	closed bool
	inside int
}

// enter reports whether a message may be accepted; leave is called once it has been handed to the runner.
func (g *messageGate) enter() (leave func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil, false
	}
	g.inside++
	return func() {
		g.mu.Lock()
		g.inside--
		g.mu.Unlock()
	}, true
}

func (g *messageGate) close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}

func (g *messageGate) isClosed() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.closed
}

func (g *messageGate) entering() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.inside
}

// streamEndGrace is how long an open event stream still lives once the turns are over: the last events of a turn reach
// its readers just after it ends.
const streamEndGrace = time.Second

// streamsEnd tells the open event streams that the daemon has no more to say. A reader follows its conversation again
// on the next process; a stream left open would hold the stop back until it is killed.
type streamsEnd struct {
	mu    sync.Mutex
	ch    chan struct{}
	ended bool
}

// soon is closed streamEndGrace after end.
func (s *streamsEnd) soon() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch == nil {
		s.ch = make(chan struct{})
	}
	return s.ch
}

func (s *streamsEnd) end() {
	s.soon()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.ended = true
		ch := s.ch
		time.AfterFunc(streamEndGrace, func() { close(ch) })
	}
}

func refuseRestarting(w http.ResponseWriter) {
	w.Header().Set("Retry-After", strconv.Itoa(restartRetrySeconds))
	writeError(w, http.StatusServiceUnavailable, "restarting", restartingMessage)
}

// v1RefuseRestarting answers a message sent while the daemon stops, and reports whether it did.
func (d *Daemon) v1RefuseRestarting(w http.ResponseWriter, r *http.Request) bool {
	if !d.messages.isClosed() {
		return false
	}
	v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "restarting", Message: restartingMessage, RetryAfter: restartRetrySeconds})
	return true
}

var turnDrainPoll = 250 * time.Millisecond

func (d *Daemon) drainTurns(timeout time.Duration) bool {
	if d.sessionRunner == nil || timeout <= 0 {
		return true
	}
	working := d.turnsStillWorking()
	if working == 0 {
		return true
	}
	if d.logger != nil {
		d.logger.Info("daemon: letting running turns finish", slog.Int("turns", working), slog.Duration("up_to", timeout))
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		time.Sleep(turnDrainPoll)
		if d.turnsStillWorking() == 0 {
			if d.logger != nil {
				d.logger.Info("daemon: every running turn finished or waits for a person")
			}
			return true
		}
	}
	if d.logger != nil {
		d.logger.Warn("daemon: stopping with turns still running", slog.Int("turns", d.turnsStillWorking()))
	}
	return false
}

func (d *Daemon) turnsStillWorking() int {
	n := d.messages.entering()
	for _, sid := range d.sessionRunner.busySessions() {
		if !d.waitsForAPerson(sid) {
			n++
		}
	}
	return n
}

func (d *Daemon) waitsForAPerson(sid string) bool {
	if d.sessionStore == nil || d.approvalRegistry == nil {
		return false
	}
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return false
	}
	st.RLock()
	defer st.RUnlock()
	for id, ap := range st.Approvals {
		if (ap.Status == "pending" || ap.Status == "") && ap.Kind != "client_tool" && d.approvalRegistry.Live(id) {
			return true
		}
	}
	return false
}
