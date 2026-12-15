package routes

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWindow_APeriodIsNamedByDatesOrCountedBackFromNow(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 30, 0, 0, time.UTC)
	day := func(s string) time.Time { d, _ := time.Parse("2006-01-02", s); return d }
	for _, tc := range []struct {
		query    string
		from, to time.Time
		custom   bool
		days     int
	}{
		{"", now.AddDate(0, 0, -30), now, false, 30},
		{"days=7", now.AddDate(0, 0, -7), now, false, 7},
		{"hours=24", now.Add(-24 * time.Hour), now, false, 1},
		{"from=2026-12-01&to=2026-12-07", day("2026-12-01"), day("2026-12-08"), true, 7},
		{"from=2026-12-01T00:00:00Z&to=2026-12-08T12:00:00Z", day("2026-12-01"), day("2026-12-08").Add(12 * time.Hour), true, 8},
		{"from=2026-12-10", day("2026-12-10"), now, true, 6},
		{"from=1796083200000&to=1796169600000", time.UnixMilli(1796083200000).UTC(), time.UnixMilli(1796169600000).UTC(), true, 1},
	} {
		w, err := parseWindow(httptest.NewRequest("GET", "/x?"+tc.query, nil), 30, 400, now)
		if err != nil {
			t.Fatalf("%q: %v", tc.query, err)
		}
		if !w.From.Equal(tc.from) || !w.To.Equal(tc.to) || w.Custom != tc.custom || w.Days() != tc.days {
			t.Fatalf("%q: got %v → %v custom=%v days=%d", tc.query, w.From, w.To, w.Custom, w.Days())
		}
	}
	for query, says := range map[string]string{
		"from=2026-12-08&to=2026-12-01": "before",
		"from=yesterday":                "not a date",
		"days=0":                        "between 1 and 400",
		"hours=-3":                      "positive",
		"days=500":                      "between 1 and 400",
		"from=2025-01-01&to=2026-12-01": "longer than 400 days",
	} {
		_, err := parseWindow(httptest.NewRequest("GET", "/x?"+query, nil), 30, 400, now)
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Fatalf("%q: error %v, want it to say %q", query, err, says)
		}
	}
}
