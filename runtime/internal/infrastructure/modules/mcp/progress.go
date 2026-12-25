package mcp

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tidert/tidert/runtime/pkg/module"
)

// progressEvery bounds how often one call is reported: a server may announce every row it reads.
const progressEvery = 500 * time.Millisecond

// followedCalls ties the progress a server announces to the call it is about.
type followedCalls struct {
	next  atomic.Uint64
	calls sync.Map // the token of a call -> *followedCall
}

type followedCall struct {
	mu     sync.Mutex
	report func(module.Progress)
	last   time.Time
	ended  bool
}

// follow asks for the progress of a call when somebody wants to see it. The returned function ends the reports: none
// comes after it, so that a finished call never looks as if it were still running.
func (f *followedCalls) follow(ctx context.Context, params *mcpsdk.CallToolParams) (end func()) {
	report := module.ProgressFrom(ctx)
	if report == nil {
		return func() {}
	}
	token := strconv.FormatUint(f.next.Add(1), 10)
	call := &followedCall{report: report}
	f.calls.Store(token, call)
	params.SetProgressToken(token)
	return func() {
		f.calls.Delete(token)
		call.mu.Lock()
		call.ended = true
		call.mu.Unlock()
	}
}

func (f *followedCalls) announced(_ context.Context, req *mcpsdk.ProgressNotificationClientRequest) {
	token, _ := req.Params.ProgressToken.(string)
	v, known := f.calls.Load(token)
	if !known {
		return
	}
	call := v.(*followedCall)
	call.mu.Lock()
	defer call.mu.Unlock()
	if call.ended || time.Since(call.last) < progressEvery {
		return
	}
	call.last = time.Now()
	call.report(module.Progress{Done: req.Params.Progress, Total: req.Params.Total, Message: req.Params.Message})
}
