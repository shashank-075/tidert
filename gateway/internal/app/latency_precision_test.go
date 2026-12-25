package app

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/config"
)

func delayed(d time.Duration, play func(http.ResponseWriter, map[string]any)) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, b map[string]any) {
		time.Sleep(d)
		play(w, b)
	}
}

func TestLatency_AUsageRowKeepsTheCallsDurationToTheNanosecond(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.routeAs(up, "m1", "up-model", id.token(t, "admin-1", "roles", []string{"admin"}))
	alice := bearer(id.token(t, "alice"))
	up.reply = delayed(3*time.Millisecond, sse(textChunk("chatcmpl-1", "hi"), finishChunk("chatcmpl-1", 3, 1)))
	body := chatOf("hi")
	body["stream"] = true
	if code, _ := g.stream(body, alice...); code != 200 {
		t.Fatalf("stream: %d", code)
	}
	var latMS int64
	var latNS, firstNS *int64
	eventually(t, "the usage row", func() bool {
		return g.pool.QueryRow(context.Background(), `SELECT latency_ms, latency_ns, first_token_ns FROM gateway_usage_events WHERE user_id = 'alice'`).Scan(&latMS, &latNS, &firstNS) == nil
	})
	if latNS == nil || firstNS == nil {
		t.Fatalf("latency_ns %v first_token_ns %v, want both stored", latNS, firstNS)
	}
	if *latNS < int64(3*time.Millisecond) || *latNS/int64(time.Millisecond) != latMS {
		t.Fatalf("latency_ns %d and latency_ms %d disagree", *latNS, latMS)
	}
	if *firstNS <= 0 || *firstNS > *latNS {
		t.Fatalf("first_token_ns %d outside the call's %d ns", *firstNS, *latNS)
	}
	if *latNS%int64(time.Millisecond) == 0 && *latNS%int64(time.Microsecond) == 0 {
		t.Fatalf("latency_ns %d looks rounded", *latNS)
	}
}

func TestLatency_TheLatencyStatsAreExactAndKeepTheirWholeMilliseconds(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.routeAs(up, "m1", "up-model", id.token(t, "admin-1", "roles", []string{"admin"}))
	alice := bearer(id.token(t, "alice"))
	up.reply = delayed(2*time.Millisecond, sse(textChunk("chatcmpl-1", "hi"), finishChunk("chatcmpl-1", 3, 1)))
	body := chatOf("hi")
	body["stream"] = true
	for i := 0; i < 3; i++ {
		g.stream(body, alice...)
	}
	var stored []int64
	eventually(t, "three usage rows", func() bool {
		rows, err := g.pool.Query(context.Background(), `SELECT latency_ns FROM gateway_usage_events WHERE user_id = 'alice' ORDER BY latency_ns`)
		if err != nil {
			return false
		}
		defer rows.Close()
		stored = stored[:0]
		for rows.Next() {
			var v int64
			_ = rows.Scan(&v)
			stored = append(stored, v)
		}
		return len(stored) == 3
	})

	admin := bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	for path, auth := range map[string][]string{"/admin/usage/latency-stats": admin, "/v1/usage/me/latency-stats": alice} {
		code, out := g.do("GET", path, nil, auth...)
		if code != 200 {
			t.Fatalf("%s: %d %s", path, code, out)
		}
		var got struct {
			Providers []map[string]any `json:"providers"`
		}
		_ = json.Unmarshal(out, &got)
		if len(got.Providers) != 1 {
			t.Fatalf("%s: %s", path, out)
		}
		p := got.Providers[0]
		if int64(p["p50_ns"].(float64)) != stored[1] {
			t.Fatalf("%s: p50_ns %v, want the middle call's %d ns", path, p["p50_ns"], stored[1])
		}
		if int64(p["max_ns"].(float64)) != stored[2] {
			t.Fatalf("%s: max_ns %v, want %d", path, p["max_ns"], stored[2])
		}
		if ms := p["p50_ms"].(float64); ms != float64((stored[1]+500000)/1000000) {
			t.Fatalf("%s: p50_ms %v is not the rounded p50", path, ms)
		}
		if p["first_token_samples"].(float64) != 3 || p["first_token_p50_ns"] == nil {
			t.Fatalf("%s: first token %v %v", path, p["first_token_samples"], p["first_token_p50_ns"])
		}
	}
}
