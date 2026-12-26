package routes

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	schemas "github.com/maximhq/bifrost/core/schemas"

	"github.com/tidert/tidert/gateway/internal/categories"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/routing"
	"github.com/tidert/tidert/gateway/internal/safego"
)

const attemptTimeoutType = "upstream_timeout"

func attemptTimeoutError(what string, limit time.Duration) *schemas.BifrostError {
	code := http.StatusGatewayTimeout
	typ := attemptTimeoutType
	return &schemas.BifrostError{
		IsBifrostError: true,
		StatusCode:     &code,
		Type:           &typ,
		Error: &schemas.ErrorField{
			Type:    &typ,
			Message: fmt.Sprintf("the provider sent no %s within %s", what, limit),
		},
	}
}

func boundedCall[T any](bf *schemas.BifrostContext, limit time.Duration, call func(*schemas.BifrostContext) (T, *schemas.BifrostError)) (T, *schemas.BifrostError) {
	if limit <= 0 {
		return call(bf)
	}
	var fired atomic.Bool
	t := time.AfterFunc(limit, func() {
		fired.Store(true)
		bf.Cancel()
	})
	v, err := call(bf)
	t.Stop()
	if err != nil && fired.Load() {
		return v, attemptTimeoutError("answer", limit)
	}
	return v, err
}

type openedStream struct {
	stream   chan *schemas.BifrostStreamChunk
	first    *schemas.BifrostStreamChunk
	credID   string
	provider string
	attempts int
	done     func()
}

func (o *openedStream) release() {
	if o != nil && o.done != nil {
		o.done()
		o.done = nil
	}
}

func (o *openedStream) source() chan *schemas.BifrostStreamChunk {
	if o.first == nil {
		return o.stream
	}
	pre := make(chan *schemas.BifrostStreamChunk, 1)
	pre <- o.first
	return pre
}

func drain(stream chan *schemas.BifrostStreamChunk) {
	if stream == nil {
		return
	}
	safego.Go("stream.drain", func() {
		for range stream {
		}
	})
}

func openBounded(bf *schemas.BifrostContext, limit time.Duration, open func(*schemas.BifrostContext) (chan *schemas.BifrostStreamChunk, *schemas.BifrostError)) (chan *schemas.BifrostStreamChunk, *schemas.BifrostStreamChunk, *schemas.BifrostError) {
	var t *time.Timer
	if limit > 0 {
		t = time.AfterFunc(limit, bf.Cancel)
	}
	stop := func() bool { return t == nil || t.Stop() }
	stream, err := open(bf)
	if err != nil {
		if !stop() {
			return nil, nil, attemptTimeoutError("first token", limit)
		}
		return nil, nil, err
	}
	var first *schemas.BifrostStreamChunk
	ok := false
	select {
	case first, ok = <-stream:
	case <-bf.Done():
	}
	if !stop() {
		drain(stream)
		return nil, nil, attemptTimeoutError("first token", limit)
	}
	if !ok {
		if bf.Err() != nil {
			code := 499
			msg := "the request was cancelled before the provider answered"
			return nil, nil, &schemas.BifrostError{IsBifrostError: true, StatusCode: &code, Error: &schemas.ErrorField{Message: msg}}
		}
		code := http.StatusBadGateway
		return nil, nil, &schemas.BifrostError{IsBifrostError: true, StatusCode: &code, Error: &schemas.ErrorField{Message: "the provider closed the stream before its first token"}}
	}
	if first != nil && first.BifrostError != nil {
		drain(stream)
		return nil, nil, first.BifrostError
	}
	return stream, first, nil
}

func (h *ChatHandler) saturated(credID string, p categories.Policy) bool {
	return p.MaxInflight > 0 && h.Health != nil && credID != "" && h.Health.Inflight(credID) >= int64(p.MaxInflight)
}

func saturatedError() *schemas.BifrostError {
	code := http.StatusTooManyRequests
	return &schemas.BifrostError{
		IsBifrostError: true,
		StatusCode:     &code,
		Error:          &schemas.ErrorField{Message: "every route of this model is at its limit of calls at once"},
	}
}

func (h *ChatHandler) routesForCaller(r *http.Request, routes []credentials.Resolved) []credentials.Resolved {
	if len(routes) <= 1 || h.Categories == nil || h.Plans == nil {
		return routes
	}
	if uid := userIDFromCtx(r); uid != "" {
		if _, planID, err := h.Plans.ResolveForUser(r.Context(), uid); err == nil && planID != "" {
			return routing.FilterByCategory(routes, h.Categories, planID)
		}
	}
	return routes
}

type streamOpener func(alt *credentials.Resolved) (*schemas.BifrostContext, string, func(*schemas.BifrostContext) (chan *schemas.BifrostStreamChunk, *schemas.BifrostError))

func (h *ChatHandler) streamWithFailover(r *http.Request, ctx *schemas.BifrostContext, primaryProvider string, resolved *models.Model, open streamOpener) (*openedStream, *schemas.BifrostError) {
	primaryCredID, primaryCategory := "", ""
	if cred, ok := credentials.FromContext(ctx); ok {
		primaryCredID, primaryCategory = cred.CredentialID, cred.Category
	}
	var routes []credentials.Resolved
	if h.Credentials != nil && resolved != nil {
		routes, _ = h.Credentials.ResolveAllRoutesForAlias(r.Context(), resolved.Alias)
		routes = h.routesForCaller(r, routes)
	}
	hasFailover := len(routes) > 1
	maxAttempts := h.policyForCategory(primaryCategory).MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 4
	}
	candidates := []*credentials.Resolved{nil}
	if hasFailover {
		for _, alt := range routing.WalkOrder(routes, h.Health) {
			if alt.CredentialID != primaryCredID && len(candidates) < maxAttempts {
				candidates = append(candidates, alt)
			}
		}
	}
	if race := h.policyForCategory(primaryCategory); race.AutoRace && len(candidates) > 1 {
		return h.streamHedged(primaryCredID, primaryCategory, primaryProvider, candidates, race, open)
	}
	attempts := 0
	var lastErr *schemas.BifrostError
	for i, alt := range candidates {
		credID, category := primaryCredID, primaryCategory
		if alt != nil {
			credID, category = alt.CredentialID, alt.Category
		}
		policy := h.policyForCategory(category)
		later := i < len(candidates)-1
		if later && h.saturated(credID, policy) {
			continue
		}
		bf, provider, call := open(alt)
		if provider == "" {
			provider = primaryProvider
		}
		var limit time.Duration
		if later {
			limit = policy.FirstToken
		}
		done := func() {}
		if h.Health != nil && credID != "" {
			h.Health.IncInflight(credID)
			id := credID
			done = func() { h.Health.DecInflight(id) }
		}
		stream, first, err := openBounded(bf, limit, call)
		attempts++
		if err == nil {
			return &openedStream{stream: stream, first: first, credID: credID, provider: provider, attempts: attempts, done: done}, nil
		}
		done()
		if alt != nil {
			bf.Cancel()
		}
		status := 0
		if err.StatusCode != nil {
			status = *err.StatusCode
		}
		if h.Health != nil && credID != "" {
			h.markUpstreamFailure(credID, classifyBfErr(err), errMessageBfChat(err), status, policy, hasFailover)
		}
		lastErr = err
		if !isRetriable(err) {
			break
		}
	}
	if lastErr == nil {
		lastErr = saturatedError()
	}
	return nil, lastErr
}

type hedgedStream struct {
	opened *openedStream
	err    *schemas.BifrostError
	credID string
	policy categories.Policy
	bf     *schemas.BifrostContext
}

func (h *ChatHandler) streamHedged(primaryCredID, primaryCategory, primaryProvider string, candidates []*credentials.Resolved, race categories.Policy, open streamOpener) (*openedStream, *schemas.BifrostError) {
	results := make(chan hedgedStream, len(candidates))
	var started []*schemas.BifrostContext
	next, running := 0, 0
	start := func() {
		for next < len(candidates) {
			i, alt := next, candidates[next]
			next++
			credID, category := primaryCredID, primaryCategory
			if alt != nil {
				credID, category = alt.CredentialID, alt.Category
			}
			policy := h.policyForCategory(category)
			later := i < len(candidates)-1
			if later && h.saturated(credID, policy) {
				continue
			}
			bf, provider, call := open(alt)
			if provider == "" {
				provider = primaryProvider
			}
			var limit time.Duration
			if later {
				limit = policy.FirstToken
			}
			done := func() {}
			if h.Health != nil && credID != "" {
				h.Health.IncInflight(credID)
				id := credID
				done = func() { h.Health.DecInflight(id) }
			}
			started = append(started, bf)
			running++
			safego.Go("stream.hedge", func() {
				res := hedgedStream{credID: credID, policy: policy, bf: bf}
				defer func() {
					if rec := recover(); rec != nil {
						code := http.StatusInternalServerError
						res.opened, res.err = nil, &schemas.BifrostError{IsBifrostError: true, StatusCode: &code, Error: &schemas.ErrorField{Message: fmt.Sprintf("hedged stream panicked: %v", rec)}}
					}
					if res.opened == nil {
						done()
					}
					results <- res
				}()
				stream, first, err := openBounded(bf, limit, call)
				if err != nil {
					res.err = err
					return
				}
				res.opened = &openedStream{stream: stream, first: first, credID: credID, provider: provider, done: done}
			})
			return
		}
	}
	start()
	var timer <-chan time.Time
	if race.RaceAfter > 0 {
		t := time.NewTimer(race.RaceAfter)
		defer t.Stop()
		timer = t.C
	} else {
		start()
	}
	var lastErr *schemas.BifrostError
	for running > 0 {
		select {
		case <-timer:
			timer = nil
			start()
		case res := <-results:
			running--
			if res.err == nil {
				for _, bf := range started {
					if bf != res.bf {
						bf.Cancel()
					}
				}
				if running > 0 {
					safego.Go("stream.hedge.losers", func() { releaseLosers(results, running) })
				}
				res.opened.attempts = len(started)
				return res.opened, nil
			}
			status := 0
			if res.err.StatusCode != nil {
				status = *res.err.StatusCode
			}
			if h.Health != nil && res.credID != "" && status != 499 {
				h.markUpstreamFailure(res.credID, classifyBfErr(res.err), errMessageBfChat(res.err), status, res.policy, true)
			}
			lastErr = res.err
			if isRetriable(res.err) {
				start()
			}
		}
	}
	if lastErr == nil {
		lastErr = saturatedError()
	}
	return nil, lastErr
}

func releaseLosers(results <-chan hedgedStream, n int) {
	for range n {
		if res := <-results; res.opened != nil {
			drain(res.opened.stream)
			res.opened.release()
		}
	}
}
