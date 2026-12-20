package contextcompact

import "context"

// Why a compaction fired.
const (
	// CauseThreshold: during a turn, the next request reached the compaction point.
	CauseThreshold = "threshold"
	// CauseThresholdAtRest: between two turns, the session's context was at or above the compaction point.
	CauseThresholdAtRest = "threshold_at_rest"
	// CauseProviderRefused: the provider refused the request as too long.
	CauseProviderRefused = "provider_refused"
	// CauseModelChange: the session moved to a model whose compaction point its context is above.
	CauseModelChange = "model_change"
	// CauseRequested: a person or a client asked for it.
	CauseRequested = "requested"
	// CauseHook: a compact_context hook of the app ran.
	CauseHook = "hook"
	// CauseRecapUpdate: no message left the context; the recap of an earlier compaction was completed.
	CauseRecapUpdate = "recap_update"
	// CauseUnspecified: the caller did not say.
	CauseUnspecified = "unspecified"
)

// How an announced compaction ended when it took nothing out of the context.
const (
	OutcomeAborted   = "aborted"
	OutcomeUnapplied = "unapplied"
)

// Cause is why a compaction fires, with the sizes it was decided on, in tokens. A size that is not known is 0.
type Cause struct {
	Reason string
	// Measured is the size of the context.
	Measured int
	// Trigger is the compaction point.
	Trigger int
	// Limit is the most a request may hold.
	Limit int
	// Provider is the size the provider gave when it refused the request.
	Provider int
}

// OverLimit reports whether a turn waits for this compaction with a request that cannot be sent as it is.
func (c Cause) OverLimit() bool {
	return c.Reason == CauseProviderRefused || c.Reason == CauseThreshold && c.Limit > 0 && c.Measured > c.Limit
}

type causeKey struct{}

// WithCause says why the compaction started with ctx fires. It is recorded with the compaction.
func WithCause(ctx context.Context, c Cause) context.Context {
	return context.WithValue(ctx, causeKey{}, c)
}

func CauseOf(ctx context.Context) Cause {
	c, _ := ctx.Value(causeKey{}).(Cause)
	if c.Reason == "" {
		c.Reason = CauseUnspecified
	}
	return c
}
