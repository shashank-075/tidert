package runtime

import (
	"context"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness/safego"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
)

const keepaliveTickInterval = 30 * time.Second

func keepaliveTicker(ctx context.Context, stop <-chan struct{}) {
	keepaliveEvery(ctx, stop, keepaliveTickInterval)
}

func keepaliveEvery(ctx context.Context, stop <-chan struct{}, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-t.C:
			safego.Run("runtime.keepalive", func() { PingTurnKeepalive(ctx) })
		}
	}
}

func isLongRunningTool(name string) bool {
	if strings.HasPrefix(name, "agent_spawn.") || strings.HasPrefix(name, "agent_spawn__") {
		return true
	}
	if _, ok := toolname.ClientToolName(toolname.Canonicalize(name)); ok {
		return true
	}
	action := name
	if i := strings.LastIndexByte(action, '.'); i >= 0 {
		action = action[i+1:]
	}
	if i := strings.LastIndex(action, "__"); i >= 0 {
		action = action[i+2:]
	}
	switch action {
	case "ask_user", "request_connection", "request_secret", "run_parallel", "use_skill", "call_app":
		return true
	}
	return false
}
