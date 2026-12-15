package app

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/config"
)

// A period is any interval: the summary, the daily series and the lists count only what happened inside it, so the
// dashboard can put this week next to the week before and show what changed.
func TestPeriods_StatisticsCountOnlyWhatHappenedInTheirPeriod(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	up.reply = usageCostReply(false, 0.01)
	for _, user := range []string{"c1", "c1", "c2", "c3", "c3"} {
		g.do("POST", "/v1/chat/completions", chatOf("q"), bearer(id.token(t, user))...)
	}
	eventually(t, "five usage rows", func() bool {
		var n int
		_ = g.pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM gateway_usage_events`).Scan(&n)
		return n == 5
	})
	today := time.Now().UTC().Truncate(24 * time.Hour)
	lastWeek, twoWeeksAgo := today.AddDate(0, 0, -3), today.AddDate(0, 0, -10)
	if _, err := g.pool.Exec(context.Background(), `UPDATE gateway_usage_events SET created_at = CASE WHEN user_id = 'c3' THEN $1::timestamptz ELSE $2::timestamptz END`, twoWeeksAgo.Add(time.Hour), lastWeek.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	day := func(t time.Time) string { return t.Format("2006-01-02") }
	summary := func(query string) (requests float64, users int) {
		var s struct {
			ActiveUsers int `json:"active_users"`
			Window      struct {
				Label string `json:"label"`
			} `json:"window"`
			Totals struct {
				Requests float64 `json:"requests"`
				Input    float64 `json:"tokens_input"`
				Output   float64 `json:"tokens_output"`
				Total    float64 `json:"tokens_total"`
			} `json:"totals"`
		}
		code, out := g.do("GET", "/admin/usage/summary?"+query, nil, g.adminAuth...)
		if code != 200 || json.Unmarshal(out, &s) != nil {
			t.Fatalf("summary %q: %d %s", query, code, out)
		}
		if s.Totals.Input+s.Totals.Output != s.Totals.Total || (s.Totals.Requests > 0 && s.Totals.Output == 0) {
			t.Fatalf("summary %q: input %v + output %v should make the total %v", query, s.Totals.Input, s.Totals.Output, s.Totals.Total)
		}
		return s.Totals.Requests, s.ActiveUsers
	}
	thisWeek := "from=" + day(today.AddDate(0, 0, -6)) + "&to=" + day(today)
	weekBefore := "from=" + day(today.AddDate(0, 0, -13)) + "&to=" + day(today.AddDate(0, 0, -7))
	if req, users := summary(thisWeek); req != 3 || users != 2 {
		t.Fatalf("this week: %v requests by %d users, want 3 by 2", req, users)
	}
	if req, users := summary(weekBefore); req != 2 || users != 1 {
		t.Fatalf("the week before: %v requests by %d users, want 2 by 1", req, users)
	}

	var series struct {
		Series []struct {
			Date  string  `json:"date"`
			Value float64 `json:"value"`
		} `json:"series"`
	}
	_, out := g.do("GET", "/admin/usage/timeline?metric=requests&"+weekBefore, nil, g.adminAuth...)
	_ = json.Unmarshal(out, &series)
	if len(series.Series) != 7 || series.Series[0].Date != day(today.AddDate(0, 0, -13)) || series.Series[6].Date != day(today.AddDate(0, 0, -7)) {
		t.Fatalf("one point a day of the week before: %s", out)
	}
	total := 0.0
	for _, p := range series.Series {
		total += p.Value
		if p.Date == day(twoWeeksAgo) && p.Value != 2 {
			t.Fatalf("two requests on %s: %s", p.Date, out)
		}
	}
	if total != 2 {
		t.Fatalf("the series counts only that week: %s", out)
	}
	if code, out := g.do("GET", "/admin/usage/summary?from="+day(today)+"&to="+day(today.AddDate(0, 0, -1)), nil, g.adminAuth...); code != 400 {
		t.Fatalf("a period that ends before it starts is refused: %d %s", code, out)
	}
}
