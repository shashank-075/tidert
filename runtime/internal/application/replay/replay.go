// Package replay runs a conversation again to compare a new runtime, model or
// prompt with the original. A recorded replay answers the tools from what the
// original recorded, so it reaches no real system. A live replay runs the
// tools for real, on a runtime whose tools reach test systems, and compares
// each call with the original's.
package replay

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

// Match says how a replayed call found its answer.
const (
	MatchExact    = "exact"
	MatchDiverged = "diverged"
	MatchLive     = "live"
	MatchRepeat   = "repeat"
	MatchNone     = "not_recorded"
)

type recorded struct {
	name string
	key  string
	args string
	out  harness.ToolOutcome
	used bool
}

type recording struct {
	mu       sync.Mutex
	live     bool
	calls    []*recorded
	matches  map[string]int
	compared []Comparison
}

// Outcome is what a tool call returned, in short.
type Outcome struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
	Text   string `json:"text,omitempty"`
}

// Verdicts compare a live call with the original's.
const (
	VerdictFixed        = "fixed"
	VerdictBroke        = "broke"
	VerdictStillFailing = "still_failing"
	VerdictSame         = "both_completed"
	VerdictNewCall      = "new_call"
	VerdictNotCalled    = "not_called"
)

// Comparison sets a live call beside the original call it stands for.
type Comparison struct {
	Tool     string   `json:"tool"`
	Args     string   `json:"args"`
	Original *Outcome `json:"original,omitempty"`
	Replay   *Outcome `json:"replay,omitempty"`
	SameArgs bool     `json:"same_args"`
	Verdict  string   `json:"verdict"`
}

func outcomeOf(out harness.ToolOutcome) *Outcome {
	o := &Outcome{Status: out.Status, Error: out.Error}
	for _, p := range out.Parts {
		o.Text += p.Text
	}
	if o.Status == "error" {
		o.Status = "errored"
	}
	return o
}

// Summary describes a loaded recording.
type Summary struct {
	ToolCalls int            `json:"tool_calls"`
	Tools     map[string]int `json:"tools"`
	Errored   int            `json:"errored"`
}

// Store holds the recordings of the conversations being replayed. While none
// runs, a tool call costs one atomic read; during a replay, a lock-free map
// read. Writers replace the map whole.
type Store struct {
	mu     sync.Mutex
	byRoot atomic.Pointer[map[string]*recording]
	active atomic.Int32
}

func New() *Store {
	s := &Store{}
	empty := map[string]*recording{}
	s.byRoot.Store(&empty)
	return s
}

func (s *Store) lookup(sessionID string) *recording {
	if s.active.Load() == 0 {
		return nil
	}
	return (*s.byRoot.Load())[root(sessionID)]
}

// Active says whether sessionID belongs to a conversation being replayed.
func (s *Store) Active(sessionID string) bool {
	return s.lookup(sessionID) != nil
}

func (s *Store) update(change func(map[string]*recording)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := *s.byRoot.Load()
	next := make(map[string]*recording, len(cur)+1)
	for k, v := range cur {
		next[k] = v
	}
	change(next)
	s.byRoot.Store(&next)
	s.active.Store(int32(len(next)))
}

func root(sessionID string) string {
	r, _, _ := strings.Cut(sessionID, "::")
	return r
}

// Key reduces a tool name to the tool itself, whatever module prefix and
// separator the runtime or the model used for it.
func Key(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.ReplaceAll(n, "__", ".")
	if i := strings.LastIndexByte(n, '.'); i >= 0 {
		n = n[i+1:]
	}
	return n
}

func sameTool(a, b string) bool {
	return a == b || strings.HasSuffix(a, "_"+b) || strings.HasSuffix(b, "_"+a)
}

func canonicalArgs(args map[string]any) string {
	if len(args) == 0 {
		return "{}"
	}
	b, err := json.Marshal(args)
	if err != nil {
		return ""
	}
	return string(b)
}

// unwrap names the tool a call ran: a call made through
// context_builder.execute_tool ran the tool in its arguments.
func unwrap(name string, args map[string]any) (string, map[string]any) {
	if Key(name) != "execute_tool" {
		return name, args
	}
	inner, _ := args["name"].(string)
	if inner == "" {
		return name, args
	}
	params := map[string]any{}
	switch p := args["params"].(type) {
	case map[string]any:
		params = p
	case string:
		_ = json.Unmarshal([]byte(p), &params)
	}
	return inner, params
}

// ErrEmpty is returned for a recording with no tool result to answer from.
var ErrEmpty = errors.New("the recording holds no tool result")

// Load records the tool results of an original conversation for the
// conversation sessionID, replacing any earlier recording for it. Only
// tool_result events are read; their order is the order calls are matched in.
func (s *Store) Load(sessionID string, events []sessionstore.Event) (Summary, error) {
	return s.load(sessionID, events, false)
}

// LoadLive makes a conversation a live replay: its tools run for real and
// each call is compared with the original's. The person-facing tools still
// answer from the recording. A recording without tool results is accepted:
// every call is then new.
func (s *Store) LoadLive(sessionID string, events []sessionstore.Event) (Summary, error) {
	return s.load(sessionID, events, true)
}

func (s *Store) load(sessionID string, events []sessionstore.Event, live bool) (Summary, error) {
	rec := &recording{matches: map[string]int{}, live: live}
	sum := Summary{Tools: map[string]int{}}
	for _, ev := range events {
		if ev.Type != sessionstore.EventToolResult || ev.Tool == nil || ev.Tool.Name == "" {
			continue
		}
		if ev.Tool.Status != "completed" && ev.Tool.Status != "errored" && ev.Tool.Status != "error" {
			continue
		}
		name, args := unwrap(ev.Tool.Name, ev.Tool.Arguments)
		out := harness.ToolOutcome{Status: ev.Tool.Status, Parts: ev.Tool.Parts, Error: ev.Tool.Error}
		if out.Status == "error" {
			out.Status = "errored"
		}
		if out.Status == "errored" {
			sum.Errored++
		}
		rec.calls = append(rec.calls, &recorded{name: name, key: Key(name), args: canonicalArgs(args), out: out})
		sum.Tools[Key(name)]++
	}
	sum.ToolCalls = len(rec.calls)
	if sum.ToolCalls == 0 && !live {
		return sum, ErrEmpty
	}
	s.update(func(m map[string]*recording) { m[root(sessionID)] = rec })
	return sum, nil
}

// Drop forgets a conversation's recording.
func (s *Store) Drop(sessionID string) {
	s.update(func(m map[string]*recording) { delete(m, root(sessionID)) })
}

// Live says whether a replayed conversation runs its tools for real.
func (s *Store) Live(sessionID string) bool {
	rec := s.lookup(sessionID)
	return rec != nil && rec.live
}

// Observe records what a tool of a live replay returned, beside the original
// call it stands for: an unused call of the same tool with the same
// arguments, else the next unused call of the same tool.
func (s *Store) Observe(sessionID, tool string, args map[string]any, got harness.ToolOutcome) {
	rec := s.lookup(sessionID)
	if rec == nil || !rec.live {
		return
	}
	name, args := unwrap(tool, args)
	key, want := Key(name), canonicalArgs(args)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var orig *recorded
	for _, sameArgs := range []bool{true, false} {
		for _, c := range rec.calls {
			if !c.used && sameTool(c.key, key) && (!sameArgs || c.args == want) {
				orig = c
				break
			}
		}
		if orig != nil {
			break
		}
	}
	cmp := Comparison{Tool: name, Args: want, Replay: outcomeOf(got)}
	if orig != nil {
		orig.used = true
		cmp.Original, cmp.SameArgs = outcomeOf(orig.out), orig.args == want
	}
	cmp.Verdict = verdict(cmp.Original, cmp.Replay)
	rec.matches[MatchLive]++
	rec.compared = append(rec.compared, cmp)
}

func verdict(orig, got *Outcome) string {
	switch {
	case orig == nil:
		return VerdictNewCall
	case got == nil:
		return VerdictNotCalled
	}
	failedThen, failsNow := orig.Status == "errored", got.Status == "errored"
	switch {
	case failedThen && !failsNow:
		return VerdictFixed
	case !failedThen && failsNow:
		return VerdictBroke
	case failedThen:
		return VerdictStillFailing
	}
	return VerdictSame
}

// Comparisons lists a live replay's calls beside the original's, then the
// original calls the replay never made.
func (s *Store) Comparisons(sessionID string) ([]Comparison, bool) {
	rec := s.lookup(sessionID)
	if rec == nil {
		return nil, false
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	out := append([]Comparison{}, rec.compared...)
	if rec.live {
		for _, c := range rec.calls {
			if !c.used {
				out = append(out, Comparison{Tool: c.name, Args: c.args, Original: outcomeOf(c.out), Verdict: VerdictNotCalled})
			}
		}
	}
	return out, true
}

// Matches counts how the replayed calls of a conversation found their answers.
func (s *Store) Matches(sessionID string) (map[string]int, bool) {
	rec := s.lookup(sessionID)
	if rec == nil {
		return nil, false
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	out := make(map[string]int, len(rec.matches))
	for k, v := range rec.matches {
		out[k] = v
	}
	return out, true
}

// Replay answers a call of a replayed conversation, sub-agents included, with
// an unused recorded call of the same tool with the same arguments, or else a
// call already answered with the same arguments. A call with other arguments
// is refused rather than answered with another call's result, and so is a
// tool the original never called: a recorded replay never reaches a real
// system and never answers wrongly.
func (s *Store) Replay(sessionID, tool string, args map[string]any) (harness.ToolOutcome, bool) {
	rec := s.lookup(sessionID)
	if rec == nil {
		return harness.ToolOutcome{}, false
	}
	name, args := unwrap(tool, args)
	key, want := Key(name), canonicalArgs(args)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	pick := func(ok func(*recorded) bool) *recorded {
		for _, c := range rec.calls {
			if ok(c) {
				return c
			}
		}
		return nil
	}
	match := MatchExact
	c := pick(func(c *recorded) bool { return !c.used && sameTool(c.key, key) && c.args == want })
	if c == nil {
		match = MatchRepeat
		c = pick(func(c *recorded) bool { return sameTool(c.key, key) && c.args == want })
	}
	if c == nil {
		if other := pick(func(c *recorded) bool { return !c.used && sameTool(c.key, key) }); other != nil {
			rec.matches[MatchDiverged]++
			return harness.ToolOutcome{
				Status:   "errored",
				Error:    fmt.Sprintf("tool=%s: not available during a replay: the original conversation called this tool with other arguments (%s), so its result would not answer this call", name, other.args),
				Metadata: map[string]any{"replay": MatchDiverged},
			}, true
		}
	}
	if c == nil {
		rec.matches[MatchNone]++
		why := "the original conversation never called this tool"
		if pick(func(c *recorded) bool { return sameTool(c.key, key) }) != nil {
			why = "the original conversation called this tool fewer times, and never with these arguments"
		}
		return harness.ToolOutcome{
			Status:   "errored",
			Error:    fmt.Sprintf("tool=%s: not available during a replay: %s", name, why),
			Metadata: map[string]any{"replay": MatchNone},
		}, true
	}
	rec.matches[match]++
	c.used = true
	out := c.out
	out.Metadata = map[string]any{"replay": match, "replay_tool": c.name}
	return out, true
}

var _ harness.LiveToolReplayer = (*Store)(nil)
