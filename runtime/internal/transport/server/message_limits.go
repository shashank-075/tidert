package server

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

func envLimit(name string, def int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name))); err == nil && v > 0 {
		return v
	}
	return def
}

// withinLimit counts one use of key against limit per window; a limit of 0
// or less is no limit.
func withinLimit(key string, limit int, window time.Duration) bool {
	return limit <= 0 || publicFormLimiter.allow(key, limit, window)
}

// visitorMayWrite bounds the messages a visitor's browser writes. A product's
// server, which acts with its secret key for its own customers, is not a
// visitor: what it sends is the product's to bound, with
// TIDE_API_REQUESTS_PER_MIN or its plans.
func (d *Daemon) visitorMayWrite(r *http.Request) bool {
	e := embedUserOf(r.Context())
	if e == nil || !e.valid() {
		return true
	}
	if p := v1PrincipalOf(r.Context()); p != nil && p.Kind == v1Project && p.User != nil {
		return true
	}
	if !withinLimit("vmsg:"+e.User, envLimit("TIDE_VISITOR_MESSAGES_PER_10MIN", 30), 10*time.Minute) {
		return false
	}
	return withinLimit("vmsg-ip:"+clientIP(r), envLimit("TIDE_VISITOR_MESSAGES_PER_IP_HOUR", 200), time.Hour)
}

func (d *Daemon) customerMayWrite(owner, appID, sessionID, channel, key, customer string) bool {
	limit := envLimit("TIDE_CUSTOMER_MESSAGES_PER_HOUR", customerPerHourDefault)
	if n := d.customerHourlyLimit(context.Background(), owner); n > 0 {
		limit = n
	}
	if publicFormLimiter.allow("cmsg:"+channel+":"+owner+":"+key, limit, time.Hour) {
		return true
	}
	if d.logger != nil {
		d.logger.Warn("customer: too many messages, the agent pauses for this customer", "channel", channel, "session", sessionID)
	}
	d.deskNotice(owner, appID, sessionID, NoticeContactFlood, map[string]string{"contact": customer})
	return false
}

// customerPerHourDefault is how many messages a customer may send in an hour
// before the agent stops answering them for a while.
const customerPerHourDefault = 60
