package module

import "context"

// ScreenKey is the entry of a tool result's metadata that holds the screen the tool shows to the user.
const ScreenKey = "screen"

type screenCallKey struct{}

// WithScreenCall marks a call made by a tool's screen, not by the agent. Its result goes back as the server wrote it.
func WithScreenCall(ctx context.Context) context.Context {
	return context.WithValue(ctx, screenCallKey{}, true)
}

func IsScreenCall(ctx context.Context) bool {
	v, _ := ctx.Value(screenCallKey{}).(bool)
	return v
}
