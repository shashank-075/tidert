package decision

import (
	"context"
	"net/http"
)

// Caller is the turn a decision is asked for.
type Caller struct {
	AppID, SessionID, AgentID string
}

type callerKey struct{}

// WithCaller names the turn whose decisions ctx carries.
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// CallerFrom is the turn ctx carries, empty when it carries none.
func CallerFrom(ctx context.Context) Caller {
	c, _ := ctx.Value(callerKey{}).(Caller)
	return c
}

// nameCaller tells the gateway which app, session and agent the request is for. Only the service that receives the user's
// token gets them: that is the operator's own gateway.
func (s *SystemOne) nameCaller(ctx context.Context, h http.Header) {
	if !s.UserToken {
		return
	}
	c := CallerFrom(ctx)
	app := c.AppID
	if app != "" && s.AppNamespace != "" {
		app = s.AppNamespace + "/" + app
	}
	for name, v := range map[string]string{
		"X-Runtime-App-Id": app, "X-Runtime-Session-Id": c.SessionID, "X-Runtime-Agent-Id": c.AgentID, "X-Runtime-Agent-Role": s.Role,
	} {
		if v != "" {
			h.Set(name, v)
		}
	}
}
