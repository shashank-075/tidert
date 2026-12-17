package runtime

import (
	"github.com/tidert/tidert/runtime/pkg/harness"
)

var (
	_ harness.Runner               = (*Engine)(nil)
	_ harness.OneShotInvoker       = (*Engine)(nil)
	_ harness.ToolExecutor         = (*Engine)(nil)
	_ harness.VoiceContextProvider = (*Engine)(nil)
	_ harness.SessionPrewarmer     = (*Engine)(nil)
	_ harness.ContextMeasurer      = (*Engine)(nil)
	_ harness.BusinessVarExpander  = (*Engine)(nil)
)

var (
	_ harness.ToolSurfaceDebugger = (*Engine)(nil)
	_ harness.RealtimeToolHost    = (*Engine)(nil)
)

func (e *Engine) ContextCacheDebug() []string {
	if cb, ok := e.Context.(interface{ CacheDebug() []string }); ok {
		return cb.CacheDebug()
	}
	return nil
}
