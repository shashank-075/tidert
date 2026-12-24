package routes

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/modal"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/wire"
)

// setCaller files the event under the app, session, run and agent the request names, as chat calls are filed.
func setCaller(e *db.UsageEvent, r *http.Request) {
	e.AppID = named(255, wire.Header(r.Header, "App-Id"), r.Header.Get("X-App-Id"), r.Header.Get("X-Title"))
	e.ExternalSID = named(255, wire.Header(r.Header, "Session-Id"), r.Header.Get("X-Session-Id"))
	e.RunID = named(64, wire.Header(r.Header, "Run-Id"))
	e.AgentID = named(64, wire.Header(r.Header, "Agent-Id"))
	e.AgentRole = named(64, wire.Header(r.Header, "Agent-Role"))
	if quota.IsProjectIdentity(e.UserID) {
		e.EndUser = named(128, wire.Header(r.Header, "End-User"))
	}
}

// named is the first value that is set, cut to what its column holds: a row the database refuses would lose the cost.
func named(limit int, values ...string) *string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			if len(v) > limit {
				v = strings.ToValidUTF8(v[:limit], "")
			}
			return &v
		}
	}
	return nil
}

// setFailure says why a call gave no answer.
func setFailure(ctx context.Context, e *db.UsageEvent, err error) {
	class, code, detail := "upstream_error", "network", err.Error()
	if up, ok := modal.AsUpstream(err); ok {
		status := up.UpstreamStatus()
		e.UpstreamStatus = &status
		detail = up.UpstreamBody()
		switch {
		case status == http.StatusUnauthorized, status == http.StatusForbidden:
			code = "auth"
		case status == http.StatusPaymentRequired:
			code = "billing"
		case status == http.StatusTooManyRequests:
			code = "rate_limit"
		case status >= 500:
			code = "upstream_5xx"
		default:
			code = "bad_request"
		}
	} else if ctx.Err() != nil {
		class, code = "client_disconnect", "client_disconnect"
	} else if errors.Is(err, context.DeadlineExceeded) {
		code = "timeout"
	}
	e.ErrorClass, e.ErrorCode, e.ErrorDetail = &class, &code, named(500, detail)
}
